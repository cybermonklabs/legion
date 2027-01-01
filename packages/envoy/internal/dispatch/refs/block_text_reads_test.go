package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions/versionstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

var (
	textsReader   = model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}
	textsLens     = uuid.NewString()
	textsAsk      = uuid.NewString()
	owedVersion   = refstest.SeededEdit + 1
	kept, dropped = refstest.SeededItem(3), refstest.SeededItem(8)
)

// TestEachReadOfABlockTextAnswersItsVersion holds each read of this package that asks
// document_block_history (refstest.HoldBlockTextReads). Item 3 stands in every version, and
// SeededVersions deletes item 8.
func TestEachReadOfABlockTextAnswersItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := refstest.SeedBlockTexts(t, database)
	placeSeededBlocks(t, database, documents)
	refstest.HoldBlockTextReads(t, database, documents, func(latest int) []refstest.BlockTextRead {
		return blockTextReads(documents[0], documents[1], documents[2], latest)
	})
}

func blockTextReads(document, deleted, owing refstest.SeededDocument, latest int) []refstest.BlockTextRead {
	origins := text.NewOrigins("https://dispatch.example")
	const pin = refstest.SeededVersions
	first := refstest.Kept(pin)[:prefixCandidateLimit]
	var ids, named, namedTakes []string
	for _, n := range first {
		ids = append(ids, refstest.SeededItem(n)+": ")
		named = append(named, refstest.SeededItem(n)+": "+document.Item(n, pin))
		namedTakes = append(namedTakes, refstest.TakeText(refstest.SeededItem(n), refstest.SeededWriter(n, pin)))
	}
	candidates := func(found []Candidate) string {
		var lines []string
		for _, candidate := range found {
			lines = append(lines, candidate.ID+": "+candidate.FirstLine)
		}
		return strings.Join(lines, "\n")
	}
	node := func(block string) string { return document.RefKey + "#" + block }
	held := func(by []model.Actor, at *int) string {
		var ids []string
		for _, actor := range by {
			ids = append(ids, actor.ID)
		}
		return fmt.Sprintf("made by %s, held at %d", strings.Join(ids, ", "), deref(at))
	}
	heldNode := func(nodes map[[2]string]resolvedNode, kind, id string) string {
		loaded := nodes[[2]string{kind, id}]
		return held(loaded.MadeBy, loaded.ParentVersion)
	}
	historyRow := func(block string, present bool, whole string) string {
		if !present {
			return fmt.Sprintf("%s: present false, %q %q %q", block, "", "", "")
		}
		opening := []rune(whole)
		return fmt.Sprintf("%s: present true, %q %q %q", block, whole, BlockTextSum(whole), string(opening[:min(len(opening), 300)]))
	}
	texts := map[Target]string{
		{Kind: BlockNodeKind, ID: node(kept)}:                document.Item(3, latest),
		{Kind: BlockNodeKind, ID: node(refstest.SeededList)}: document.List(latest),
	}
	textsTakes := []string{refstest.TakeText(kept, refstest.SeededWriter(3, latest)), refstest.TakeText(refstest.SeededList, latest)}
	if stands := document.Item(16, latest); stands != "" {
		texts[Target{Kind: BlockNodeKind, ID: node(refstest.SeededItem(16))}] = stands
		textsTakes = append(textsTakes, refstest.TakeText(refstest.SeededItem(16), refstest.SeededWriter(16, latest)))
	}
	return []refstest.BlockTextRead{
		{
			Name: "the columns of document_block_history",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				rows, err := tx.Query(ctx, `
					select block_id, present, text, text_sha256, opening from document_block_history
					where artifact_id = $1 and block_id = any($2) and version = $3 order by block_id
				`, document.ID, []string{dropped, refstest.SeededItem(9), refstest.SeededList}, pin)
				if err != nil {
					return "", err
				}
				var lines []string
				var block string
				var present bool
				var whole, digest, opening *string
				_, err = pgx.ForEachRow(rows, []any{&block, &present, &whole, &digest, &opening}, func() error {
					lines = append(lines, fmt.Sprintf("%s: present %t, %q %q %q", block, present, deref(whole), deref(digest), deref(opening)))
					return nil
				})
				return strings.Join(lines, "\n"), err
			},
			Want: strings.Join([]string{
				historyRow(dropped, false, ""),
				historyRow(refstest.SeededItem(9), true, document.Item(9, pin)),
				historyRow(refstest.SeededList, true, document.List(pin)),
			}, "\n"),
			Takes: []string{
				refstest.TakeText(refstest.SeededItem(9), pin), refstest.TakeDigest(refstest.SeededItem(9), pin), refstest.TakeOpening(refstest.SeededItem(9), pin),
				refstest.TakeText(refstest.SeededList, pin), refstest.TakeDigest(refstest.SeededList, pin), refstest.TakeOpening(refstest.SeededList, pin),
			},
		},
		{
			Name: "BlockTextAt",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				read, err := BlockTextAt(ctx, tx, document.ID, dropped, pin-1)
				return fmt.Sprintf("%s, removed at %d, earliest %d", deref(read.Text), read.RemovedVersion, read.Earliest), err
			},
			Want:  fmt.Sprintf("%s, removed at %d, earliest 1", document.Item(8, pin-1), pin),
			Takes: []string{refstest.TakeText(dropped, refstest.SeededWriter(8, pin-1))},
		},
		{
			Name: "BlockTextAt of a version that the index owes",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				read, err := BlockTextAt(ctx, tx, owing.ID, kept, owedVersion)
				return fmt.Sprintf("exists %t, indexed %t, text %t", read.Exists, read.Indexed, read.Text != nil), err
			},
			Want: "exists true, indexed false, text false",
		},
		{
			Name: "CurrentBlockText",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				return CurrentBlockText(ctx, tx, document.ID, kept)
			},
			Want:  document.Item(3, latest),
			Takes: []string{refstest.TakeText(kept, refstest.SeededWriter(3, latest))},
		},
		{
			Name: "RecordedBlockTextAt",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				return RecordedBlockTextAt(ctx, tx, document.ID, kept, 3)
			},
			Want:  document.Item(3, 3),
			Takes: []string{refstest.TakeText(kept, 3)},
		},
		{
			Name: "respelledBlocks",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				respelled, err := respelledBlocks(ctx, tx, versions.HeadForm, document.ID, []respellCandidate{
					{block: pmdoc.BlockOffset{ID: kept}, body: document.Item(3, 3), storedAt: 3},
					{block: pmdoc.BlockOffset{ID: refstest.SeededList}, body: "Another text.", storedAt: 3},
					{block: pmdoc.BlockOffset{ID: dropped}, body: "Another text.", storedAt: pin},
				})
				var ids []string
				for _, candidate := range respelled {
					ids = append(ids, candidate.block.ID)
				}
				return strings.Join(ids, ", "), err
			},
			Want:  kept,
			Takes: []string{refstest.TakeText(kept, 3), refstest.TakeText(refstest.SeededList, 3)},
		},
		{
			Name: "blockPrefixCandidates",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				found, err := blockPrefixCandidates(ctx, tx, &textsReader, Scope{Document: document.RefKey, Version: pin}, "ITEM-", Viewer{Human: true, Origins: origins, Projects: model.Viewer{All: true}})
				return candidates(found), err
			},
			Want:  strings.Join(named, "\n"),
			Takes: namedTakes,
		},
		{
			Name: "blockShortIDCandidates",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				ids := []ShortID{
					{Kind: "block", Scope: Scope{Document: document.RefKey, Version: pin}, Prefix: "item-"},
					{Kind: "block", Scope: Scope{Document: document.RefKey, Version: 2}, Prefix: kept},
				}
				found := map[ShortID][]Candidate{}
				err := blockShortIDCandidates(ctx, tx, &textsReader, model.Viewer{All: true}, ids, true, found)
				return candidates(slices.Concat(found[ids[0]], found[ids[1]])), err
			},
			Want: strings.Join(append(ids, kept+": "), "\n"),
		},
		{
			Name: "BlockTexts",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				texts, _, err := BlockTexts(ctx, tx, textsReader, []Target{
					{Kind: BlockNodeKind, ID: node(kept)}, {Kind: BlockNodeKind, ID: node(refstest.SeededList)}, {Kind: BlockNodeKind, ID: node(refstest.SeededItem(16))},
				})
				return fmt.Sprint(texts), err
			},
			Want:  fmt.Sprint(texts),
			Takes: textsTakes,
		},
		{
			Name: "OutermostContainers",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				block := DocumentBlock{ArtifactID: document.ID, BlockID: kept}
				outermost, err := OutermostContainers(ctx, tx, []DocumentBlock{block})
				container, _ := outermost.Of(block)
				return container, err
			},
			Want:  document.List(latest),
			Takes: []string{refstest.TakeText(refstest.SeededList, latest)},
		},
		{
			Name: "OutermostContainerAt",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				container, _, _, err := OutermostContainerAt(ctx, tx, DocumentBlock{ArtifactID: document.ID, BlockID: kept}, 2)
				return container, err
			},
			Want:  document.List(2),
			Takes: []string{refstest.TakeText(refstest.SeededList, 2)},
		},
		{
			Name: "DeletedDocumentBlockNames",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				names, err := DeletedDocumentBlockNames(ctx, tx, textsReader, []DocumentBlockAddress{
					{Document: deleted.RefKey, Block: dropped, Pin: pin - 1}, {Document: deleted.RefKey, Block: dropped, Pin: pin},
				})
				var lines []string
				for index := range 2 {
					name, named := names[index]
					lines = append(lines, fmt.Sprintf("%t by %q", named, deref(name.DeletedBy).ID))
				}
				return strings.Join(lines, "\n"), err
			},
			Want: "true by \"alice\"\nfalse by \"\"",
		},
		{
			Name: "RemovedBlockNode",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				removed, err := RemovedBlockNode(ctx, tx, model.GraphNode{ID: document.ID}, node(dropped), dropped, pin)
				return held(removed.MadeBy, removed.ParentVersion), err
			},
			Want: fmt.Sprintf("made by alice, held at %d", pin-1),
		},
		{
			Name: "loadBlockNodes",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				nodes := map[[2]string]resolvedNode{}
				err := loadNodes(ctx, tx, loadBlockNodes, textsReader, BlockNodeKind, false, noScopes, []string{node(kept)}, nodes)
				return heldNode(nodes, BlockNodeKind, node(kept)), err
			},
			Want: "made by alice, held at 1",
		},
		{
			Name: "loadAskNodes",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				nodes := map[[2]string]resolvedNode{}
				err := loadNodes(ctx, tx, loadAskNodes, textsReader, graphstore.KindAsk, false, noScopes, []string{textsAsk}, nodes)
				return heldNode(nodes, graphstore.KindAsk, textsAsk), err
			},
			Want: "made by alice, held at 1",
		},
		{
			Name: "loadReasoningNodes",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				nodes := map[[2]string]resolvedNode{}
				err := loadNodes(ctx, tx, loadReasoningNodes, textsReader, graphstore.KindLens, false, noScopes, []string{textsLens}, nodes)
				return heldNode(nodes, graphstore.KindLens, textsLens), err
			},
			Want: fmt.Sprintf("made by alice, held at %d", pin-1),
		},
		{
			Name: "PinnedParent",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				parent, err := PinnedParent(ctx, tx, BlockNodeKind, node(dropped))
				return deref(parent).Ref, err
			},
			Want: fmt.Sprintf("dispatch://%s/artifact/%s#b-%s@v%d", refstest.SeededProject, document.Slug, dropped, pin-1),
		},
		{
			Name: "OwedBlockNode",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				block, owed, err := OwedBlockNode(ctx, tx, textsReader, owing.RefKey+"#"+kept)
				return fmt.Sprintf("owed %t, %s", owed, held(block.Node.MadeBy, block.Node.ParentVersion)), err
			},
			Want: fmt.Sprintf("owed true, made by alice, held at %d", owedVersion),
		},
	}
}

func deref[T any](value *T) T {
	if value == nil {
		var zero T
		return zero
	}
	return *value
}

func placeSeededBlocks(t *testing.T, database *store.Store, documents []refstest.SeededDocument) {
	t.Helper()
	ctx := context.Background()
	document, deleted, owing := documents[0], documents[1], documents[2]
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin placing the seeded blocks: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var at time.Time
	if err := tx.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1 and number = 1`, document.ID).Scan(&at); err != nil {
		t.Fatalf("read when the first version was written: %v", err)
	}
	list := document.RefKey + "#" + refstest.SeededList
	node := func(kind, supertag, id string) graphstore.Node {
		return graphstore.Node{Kind: kind, ID: id, Supertag: supertag, Visibility: graphstore.VisibilityProject,
			State: graphstore.StateLive, Project: refstest.SeededProject, MadeAt: at, MadeBy: textsReader, SourceEvent: graphstore.NoEvent}
	}
	partOf := func(kind, id, toKind, toID string) graphstore.Tuple {
		return graphstore.Tuple{FromKind: kind, FromID: id, Kind: graphstore.TuplePartOf, ToKind: toKind, ToID: toID,
			At: at, Who: textsReader, SourceEvent: graphstore.NoEvent, Asserted: true}
	}
	if err := graphstore.Write(ctx, tx, []graphstore.Node{
		node(BlockNodeKind, BlockSupertag, document.RefKey+"#"+kept),
		node(BlockNodeKind, BlockSupertag, list),
		node(BlockNodeKind, BlockSupertag, document.RefKey+"#"+refstest.SeededItem(16)),
		node(BlockNodeKind, DecisionSupertag, owing.RefKey+"#"+kept),
		node(graphstore.KindLens, graphstore.KindLens, textsLens),
	}, []graphstore.Tuple{
		partOf(BlockNodeKind, document.RefKey+"#"+kept, BlockNodeKind, list),
		partOf(BlockNodeKind, list, graphstore.KindArtifact, document.RefKey),
		partOf(graphstore.KindLens, textsLens, BlockNodeKind, document.RefKey+"#"+dropped),
	}); err != nil {
		t.Fatalf("state the seeded blocks' nodes: %v", err)
	}
	for _, seed := range []struct {
		what, statement string
		arguments       []any
	}{
		{"the current rows of the document's blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, parent_block_id, node_kind, node_address)
			values ($1, $3, $2 || '#' || $3, 'bullet_list', 'sha', 'excerpt', 1, now(), null, $5, $2 || '#' || $3),
			       ($1, $4, $2 || '#' || $4, 'paragraph', 'sha', 'excerpt', 1, now(), $3, $5, $2 || '#' || $4),
			       ($1, $6, $2 || '#' || $6, 'paragraph', 'sha', 'excerpt', 1, now(), $3, $5, $2 || '#' || $6)`,
			[]any{document.ID, document.RefKey, refstest.SeededList, kept, BlockNodeKind, refstest.SeededItem(16)}},
		{"an ask in the kept item", `
			insert into asks (id, author, question, artifact_id, block_artifact_id, block_id)
			values ($1, '{"kind":"user","id":"alice"}', 'Which item?', $2, $2, $3)`, []any{textsAsk, document.ID, kept}},
		{"the second document's delete mark", `
			insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, []any{deleted.ID}},
	} {
		if _, err := tx.Exec(ctx, seed.statement, seed.arguments...); err != nil {
			t.Fatalf("seed %s: %v", seed.what, err)
		}
	}
	row, err := versionstest.CopyRow(versions.HeadForm, uuid.NewString(), owing.ID, owedVersion, owing.List(refstest.SeededEdit),
		`[{"kind":"user","id":"alice"}]`, false, at, 1, map[string]int{})
	if err != nil {
		t.Fatalf("make the version the third document's index owes: %v", err)
	}
	if err := versionstest.CopyVersions(ctx, tx, versions.HeadForm, [][]any{row}); err != nil {
		t.Fatalf("write the version the third document's index owes: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seeded blocks: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the seeded blocks: %v", err)
	}
}
