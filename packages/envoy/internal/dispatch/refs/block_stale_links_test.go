package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestAStaleIndexPassKeepsTheTuplesAnotherWriterStatesOutOfAKeptBlock(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	document := newParentDocument(t, database, "STALE", "spec")
	ctx := context.Background()
	writer := model.Actor{Kind: "user", ID: "alice"}
	at := time.Now().UTC().Truncate(time.Microsecond)
	const (
		run        = "5a1e0000-1e45-4000-8000-000000000001"
		constraint = "5a1e0000-1e45-4000-8000-0000000000c1"
	)
	requirement := "Every read is cached for a minute.\n"
	versionOf := func(paragraph string) blockDoc {
		markdown := requirement + paragraph
		return blockDoc{markdown: markdown, blocks: []pmdoc.BlockOffset{
			{ID: "r1", Type: "requirement", From: 0, To: len(requirement)},
			{ID: "p1", Type: "paragraph", From: len(requirement), To: len(markdown)},
		}}
	}
	first := versionOf("See dispatch://" + document.refKey + "#b-r1.\n")
	later := versionOf("See the requirement above.\n")
	r1, p1 := document.address("r1"), document.address("p1")

	interactionNodes, interactionTuples := graphstore.InteractionFacts(graphstore.Interaction{
		ID: run, Author: writer, Project: parentProject("STALE"),
		Words: "Cache every read for a minute.", At: at, EndsAt: at.Add(time.Minute),
	})
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, interactionNodes, interactionTuples)
	}); err != nil {
		t.Fatalf("write the run's interaction: %v", err)
	}

	firstRecord := document.writeVersion(t, 1, first.markdown, writer)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, won, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 1, firstRecord.at, first.markdown, first.blocks,
			text.ExtractAt(first.markdown, text.NewOrigins("https://dispatch.example")), nil, text.Origins{}, TypedFacts{})
		if err != nil || !won {
			t.Fatalf("index version 1 (won %t): %v", won, err)
		}
		return graphstore.Caused(store.WithRun(ctx, run), tx, write, firstRecord.event)
	}); err != nil {
		t.Fatalf("append what version 1 stated for the run: %v", err)
	}
	requireCurrentOut(t, database.Pool, p1, "mentions", []string{BlockNodeKind + "/" + r1}, "after version 1")
	for _, block := range []string{r1, p1} {
		requireCurrentOut(t, database.Pool, block, graphstore.TupleChangedByRun,
			[]string{graphstore.KindInteraction + "/" + run}, "after version 1, indexed for the run")
	}

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{{
			Type: graphstore.TypeConstraint, ID: constraint,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: parentProject("STALE"),
			MadeAt: at, MadeBy: writer, SourceEvent: graphstore.NoEvent,
		}}, []graphstore.Tuple{{
			FromKind: BlockNodeKind, FromID: r1, Kind: graphstore.LinkConstrainedBy,
			ToKind: graphstore.KindConstraint, ToID: constraint,
			At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
		}})
	}); err != nil {
		t.Fatalf("hold the requirement to the constraint: %v", err)
	}
	constrained := []string{graphstore.KindConstraint + "/" + constraint}
	requireCurrentOut(t, database.Pool, r1, graphstore.TupleConstrainedBy, constrained, "after the pointer's write")

	document.writeVersion(t, 2, later.markdown, writer)
	for _, statement := range []string{
		`delete from block_refs where artifact_id = $1::uuid and kind = 'mentions'`,
		`insert into document_indexed_versions (artifact_id, version) values ($1::uuid, 2)`,
		`update document_block_versions set version = 2 where artifact_id = $1::uuid`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, document.artifact); err != nil {
			t.Fatalf("index version 2 as the previous release: %s: %v", statement, err)
		}
	}
	var storeVersion, standing int
	if err := database.Pool.QueryRow(ctx, `select store_version, version from document_block_versions where artifact_id = $1::uuid`,
		document.artifact).Scan(&storeVersion, &standing); err != nil || storeVersion != 1 || standing != 2 {
		t.Fatalf("the document's blocks stand at version %d with the store's statement at %d (%v), want 2 and 1", standing, storeVersion, err)
	}

	won, stated := document.indexVersion(t, 3, later, document.writeVersion(t, 3, later.markdown, writer))
	if !won {
		t.Fatal("version 3 lost the revision fence")
	}
	for _, tuple := range stated {
		t.Logf("version 3 stated %s %s %s %s/%s asserted %t", tuple.FromKind, tuple.FromID, tuple.Name(), tuple.ToKind, tuple.ToID, tuple.Asserted)
		if !tuple.Asserted && (tuple.Name() == graphstore.TupleConstrainedBy || tuple.Name() == graphstore.TupleChangedByRun) {
			t.Errorf("the stale pass over version 3 retracted %s's %s to %s/%s, which no version decides",
				tuple.FromID, tuple.Name(), tuple.ToKind, tuple.ToID)
		}
	}
	requireCurrentOut(t, database.Pool, p1, "mentions", nil, "after the stale pass over version 3")
	requireCurrentOut(t, database.Pool, r1, graphstore.TupleConstrainedBy, constrained, "after the stale pass over version 3")
	for _, block := range []string{r1, p1} {
		requireCurrentOut(t, database.Pool, block, graphstore.TupleChangedByRun,
			[]string{graphstore.KindInteraction + "/" + run}, "after the stale pass over version 3")
	}
}

func citingDocument(from, to int, extra ...string) blockDoc {
	var markdown strings.Builder
	var blocks []pmdoc.BlockOffset
	add := func(id, target string) {
		start := markdown.Len()
		fmt.Fprintf(&markdown, "See dispatch://%s now.\n", target)
		blocks = append(blocks, pmdoc.BlockOffset{ID: id, Type: "paragraph", From: start, To: markdown.Len()})
		markdown.WriteString("\n")
	}
	for position, target := range extra {
		add(fmt.Sprintf("x%d", position), target)
	}
	for number := from; number < to; number++ {
		add(fmt.Sprintf("p%d", number), fmt.Sprintf("CORE-%d", number))
	}
	return blockDoc{markdown: markdown.String(), blocks: blocks}
}

func TestDroppedLinksAreDeletedThroughTheirKey(t *testing.T) {
	t.Parallel()
	const links = 5000
	ctx := context.Background()
	database := parentDatabase(t)
	document := newParentDocument(t, database, "DROPKEY", "spec")
	writer := model.Actor{Kind: "user", ID: "alice"}
	origins := text.NewOrigins("https://dispatch.example")
	index := func(number int, doc blockDoc, commit bool) *explaintest.RecordedTx {
		t.Helper()
		var record versionRecord
		if commit {
			record = document.writeVersion(t, number, doc.markdown, writer)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the index of version %d: %v", number, err)
		}
		defer tx.Rollback(ctx)
		recorded := &explaintest.RecordedTx{Tx: tx}
		located := text.ExtractAt(doc.markdown, origins)
		_, won, write, err := IndexBlocks(ctx, recorded, versions.HeadForm, document.artifact, number, record.at, doc.markdown, doc.blocks,
			located, nil, text.Origins{}, TypedFacts{})
		if err != nil || !won {
			t.Fatalf("index version %d (won %t): %v", number, won, err)
		}
		if _, err := replaceRefs(ctx, recorded, "artifact", document.artifact, text.Refs(located), nil, false); err != nil {
			t.Fatalf("write the references of version %d: %v", number, err)
		}
		if !commit {
			return recorded
		}
		if err := graphstore.Caused(ctx, tx, write, record.event); err != nil {
			t.Fatalf("append what version %d stated: %v", number, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the index of version %d: %v", number, err)
		}
		return recorded
	}
	stored := func() (blockLinks, references int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from block_refs where artifact_id = $1::uuid),
			       (select count(*) from refs where from_kind = 'artifact' and from_id = $1::text)
		`, document.artifact).Scan(&blockLinks, &references); err != nil {
			t.Fatalf("count the stored links: %v", err)
		}
		return blockLinks, references
	}

	pastTheBound := "CORE-1/artifact/" + randText(text.MaxTargetBytes-len("CORE-1/#x")) + "#b-x"
	index(1, citingDocument(1, links+1, pastTheBound), true)
	if blockLinks, references := stored(); blockLinks != links+1 || references != links+1 {
		t.Fatalf("version 1 stored %d block links and %d references, want %d of each", blockLinks, references, links+1)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id)
		select 'comment', gen_random_uuid()::text, 'issue', 'CORE-' || n from generate_series(1, $1::int) n
	`, 4*links); err != nil {
		t.Fatalf("store the references of other sources: %v", err)
	}
	other := newParentDocument(t, database, "DROPTWO", "spec")
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		select $1::uuid, 'b' || n || '-' || k, $2 || '#b' || n || '-' || k, 'issue', 'CORE-' || n, 'mentions', 1
		from generate_series(1, $3::int) n cross join generate_series(1, 4) k
	`, other.artifact, other.refKey, links); err != nil {
		t.Fatalf("store the links of another document to the same targets: %v", err)
	}
	for _, table := range []string{"block_refs", "refs"} {
		if _, err := database.Pool.Exec(ctx, "vacuum analyze "+table); err != nil {
			t.Fatalf("analyze %s: %v", table, err)
		}
	}

	later := citingDocument(links/2+1, links+1)
	sent := index(2, later, false)
	for _, test := range []struct {
		marker, index string
		columns       []string
	}{
		{"delete from block_refs", "block_refs_pkey", []string{"artifact_id", "block_id", "to_kind", "to_id", "kind"}},
		{"delete from refs r", "refs_pkey", []string{"from_kind", "from_id", "to_kind", "to_id"}},
	} {
		deletes := 0
		for _, statement := range sent.Sent {
			if !strings.Contains(statement.SQL, test.marker) {
				continue
			}
			deletes++
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, "force_generic_plan", "json")
			keyed := slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool {
				return scan.Index == test.index && !slices.ContainsFunc(test.columns, func(column string) bool {
					return !explaintest.CondNamesFirstKey(scan.Cond, column)
				})
			})
			if !keyed {
				t.Errorf("%q searches %s by fewer columns than %v:\n%s\n%s", test.marker, test.index, test.columns, explaintest.Outline(t, plan), plan)
			}
		}
		if deletes == 0 {
			t.Errorf("version 2 drops links and references and sends no %q", test.marker)
		}
	}

	index(2, later, true)
	if blockLinks, references := stored(); blockLinks != links/2 || references != links/2 {
		t.Errorf("version 2 left %d block links and %d references, want %d of each", blockLinks, references, links/2)
	}
	for _, statement := range index(3, later, true).Sent {
		if strings.Contains(statement.SQL, "delete from block_refs") || strings.Contains(statement.SQL, "delete from refs r") {
			t.Errorf("a version that drops no link sends:\n%s", statement.SQL)
		}
	}
}

func TestAPartialPassKeepsLinksOutsideItsScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	document := newParentDocument(t, database, "SCOPE", "notes")
	writer := model.Actor{Kind: "user", ID: "alice"}
	spec := "dispatch://" + document.issue + "/artifact/notes#b-r1"
	requirement := ":::requirement{#r1}\nA requirement.\n:::\n\n"
	first := renderTypedVersion(t, requirement+":::decision{#d1 shaped=\""+spec+"\"}\nWe chose REST, as dispatch://CORE-1 asks.\n:::\n\nSee dispatch://CORE-2.\n")
	firstRecord := document.writeVersion(t, 1, first.markdown, writer)
	indexWhole(t, database, document, 1, first, firstRecord)
	if typed, mentions := typedRowsOf(t, database.Pool, document.artifact), mentionRows(t, database.Pool, document.artifact); len(typed) != 2 || mentions != 2 {
		t.Fatalf("version 1 wrote the typed rows %v and %d mentions, want the decision's author and shaped, and 2", typed, mentions)
	}

	second := renderTypedVersion(t, requirement+":::decision{#d1}\nWe chose REST.\n:::\n\nNothing to see.\n")
	secondRecord := document.writeVersion(t, 2, second.markdown, writer)
	commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
		facts, err := versionFacts(ctx, tx, document.artifact, 2, second, writerSources(tx, document.artifact, writer))
		if err != nil {
			return graphstore.Uncaused{}, err
		}
		return indexTypedAlone(ctx, tx, document.artifact, 2, secondRecord.at, facts)
	}, secondRecord.event)
	want := []string{"d1 decided_by -> person alice on block:" + document.address("d1")}
	if got := typedRowsOf(t, database.Pool, document.artifact); !slices.Equal(got, want) {
		t.Errorf("the typed pass of version 2 left the typed rows %v, want %v", got, want)
	}
	if mentions := mentionRows(t, database.Pool, document.artifact); mentions != 2 {
		t.Errorf("the typed pass of version 2 left %d mentions, want the 2 of the index it is no part of", mentions)
	}
}

func requireCurrentOut(t *testing.T, q store.Queryer, address, kind string, want []string, when string) {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), q, BlockNodeKind, address, []string{kind})
	if err != nil {
		t.Fatalf("%s: read the %s out of %s: %v", when, kind, address, err)
	}
	got := make([]string, len(held))
	for index, tuple := range held {
		got[index] = tuple.ToKind + "/" + tuple.ToID
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: %s holds the %s %v, want %v", when, address, kind, got, want)
	}
}

// Postgres expects few rows that wait for a node or a position, and one row in all of a table that was
// analyzed before its rows were committed. Where it reads the rows of the document or the comment for
// each named link, one of these statements handles over a hundred million rows.
func TestThousandsOfLinksAreWrittenFromFewRowsEach(t *testing.T) {
	t.Parallel()
	const links, rowsForEach = 13107, 16
	database := storetest.Open(t)
	ctx := context.Background()
	setup, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Rollback(ctx)
	createReferenceProject(t, setup, "CORE")
	createReferenceIssue(t, setup, "CORE-1", "CORE")
	document, refKey := createReferenceArtifact(t, setup, "", "CORE", "design")
	comment := createReferenceComment(t, setup, "CORE-1")
	if err := setup.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	commentTables, err := ItemComment.tables()
	if err != nil {
		t.Fatal(err)
	}
	position := int64(7)
	indexing := BlockIndexing{artifactID: document, refKey: refKey, version: 2, namesSurvivingRows: true}
	for i := 1; i <= links; i++ {
		link := indexedLink{blockPair: blockPair{
			blockID: fmt.Sprintf("block-%d", i), kind: graphstore.LinkMentions, target: Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", i)},
		}, createdAt: time.Now(), sourceSeq: &position}
		indexing.pairs, indexing.planned = append(indexing.pairs, link.blockPair), append(indexing.planned, link)
	}
	indexing.copied = indexing.planned
	rehoming := BlockIndexing{artifactID: document, refKey: refKey, version: 2, rehomed: indexing.planned}
	dropping := BlockIndexing{artifactID: document, version: 2, dropped: indexing.pairs}
	commentDropping := ItemIndexing{kind: ItemComment, tables: commentTables, itemID: comment, dropped: indexing.pairs}
	for _, planned := range []struct {
		name, mode string
		analyzed   bool
	}{
		{"force_custom_plan", "force_custom_plan", false},
		{"force_generic_plan", "force_generic_plan", false},
		{"force_generic_plan, analyzed before the rows were committed", "force_generic_plan", true},
	} {
		t.Run(planned.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			for _, statement := range []string{`
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				select 'block', $2 || '#block-' || i, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
				from generate_series(1, $3::int) as i where $1::uuid is not null
			`, `
				insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				select $1::uuid, 'block-' || i, $2 || '#block-' || i, 'issue', 'CORE-' || i, 'mentions', 1
				from generate_series(1, $3::int) as i
			`} {
				if _, err := tx.Exec(ctx, statement, document, refKey, links); err != nil {
					t.Fatalf("store the links: %v", err)
				}
			}
			if _, err := tx.Exec(ctx, `
				insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
				select $1::uuid, 'block-' || i, 'comment/' || $1::uuid::text || '#block-' || i, 'issue', 'CORE-' || i, 'mentions'
				from generate_series(1, $2::int) as i
			`, comment, links); err != nil {
				t.Fatalf("store the links of the comment: %v", err)
			}
			if planned.analyzed {
				analyzeRelations(t, database, "graph_nodes", "block_refs", "comment_block_refs")
			}
			statements := explaintest.BatchedBy(t, func(recorded pgx.Tx) error {
				return store.RunWrite(ctx, recorded, func(b *store.WriteBatch) error {
					indexing.queueBlockRefs(b)
					rehoming.queueRehomed(b)
					dropping.queueBlockRefs(b)
					commentDropping.queueBlockRefs(b)
					return nil
				})
			})
			for index, plan := range explaintest.ExplainEach(t, ctx, tx, statements, planned.mode) {
				if handled := explaintest.RowsHandled(explaintest.Nodes(t, plan)); handled > rowsForEach*links {
					t.Errorf("statement %d handled %.0f rows for %d links, want at most %d:\n%s",
						index+1, handled, links, rowsForEach*links, explaintest.Outline(t, plan))
				}
			}
			if _, err := tx.Exec(ctx, `select set_config('plan_cache_mode', $1, true)`, planned.mode); err != nil {
				t.Fatal(err)
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				indexing.queueBlockRefs(b)
				return nil
			}); err != nil {
				t.Fatalf("name the nodes and copy the positions: %v", err)
			}
			var written int
			if err := tx.QueryRow(ctx, `
				select count(*) from block_refs
				where artifact_id = $1 and node_kind = 'block' and node_address = from_node and source_seq = 7
			`, document).Scan(&written); err != nil {
				t.Fatal(err)
			}
			if written != links {
				t.Errorf("%d links have their node and their position, want %d", written, links)
			}
		})
	}
}

// PostgreSQL checks a key with a statement of its own for each written row. Under the plan_cache_mode
// of a long list it plans that statement again each time, and no plan of the write shows it.
func TestTheKeysOfALongListAreCheckedUnderTheSettingBeforeIt(t *testing.T) {
	t.Parallel()
	const links = 100
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	document, refKey := createReferenceArtifact(t, tx, "", "CORE", "design")
	comment := createReferenceComment(t, tx, "CORE-1")
	commentTables, err := ItemComment.tables()
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'block', $2 || '#block-' || i, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
		from generate_series(1, $3::int) as i where $1::uuid is not null
	`, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select $1::uuid, 'block-' || i, $2 || '#block-' || i, 'paragraph', '', '', 1, now() from generate_series(1, $3::int) as i
	`, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		select $1::uuid, 'block-' || i, $2 || '#block-' || i, 'issue', 'CORE-' || i, 'mentions', 1 from generate_series(1, $3::int) as i
	`} {
		if _, err := tx.Exec(ctx, statement, document, refKey, links); err != nil {
			t.Fatalf("store the blocks and their links: %v", err)
		}
	}
	for _, statement := range []string{
		`create temporary table key_checks (written text, mode text)`,
		`create function note_key_check() returns trigger language plpgsql as $$ begin
			insert into key_checks values (tg_table_name || ' ' || lower(tg_op), current_setting('plan_cache_mode'));
			return null;
		end $$`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("note the setting that each key is checked under: %v", err)
		}
	}
	rows, err := tx.Query(ctx, `
		select format('create trigger note_key_check after insert or update of %s on %s for each row execute function note_key_check()',
		              string_agg(distinct quote_ident(a.attname), ', '), c.conrelid::regclass)
		from pg_constraint c join pg_attribute a on a.attrelid = c.conrelid and a.attnum = any(c.conkey)
		where c.contype = 'f' and c.conrelid in ('document_blocks'::regclass, 'block_refs'::regclass, 'comment_block_refs'::regclass)
		group by c.conrelid
	`)
	if err != nil {
		t.Fatal(err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, trigger); err != nil {
			t.Fatalf("%s: %v", trigger, err)
		}
	}

	indexing := BlockIndexing{artifactID: document, refKey: refKey, version: 2, namesSurvivingRows: true,
		placedParents: make([]*string, links), placedPositions: make([]*int32, links)}
	rehoming := BlockIndexing{artifactID: document, refKey: refKey, version: 2}
	for i := 1; i <= links; i++ {
		link := indexedLink{named: true, createdAt: time.Now(), blockPair: blockPair{
			blockID: fmt.Sprintf("block-%d", i), kind: graphstore.LinkMentions, target: Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", i)},
		}}
		indexing.pairs, indexing.planned = append(indexing.pairs, link.blockPair), append(indexing.planned, link)
		indexing.placedIDs, rehoming.rehomed = append(indexing.placedIDs, link.blockID), append(rehoming.rehomed, link)
	}
	recording := ItemIndexing{kind: ItemComment, tables: commentTables, itemID: comment, at: time.Now(), pairs: indexing.pairs}
	writePhase(t, tx, "place the blocks", indexing.queueBlockParents)
	writePhase(t, tx, "name the nodes of the links", indexing.queueBlockRefs)
	writePhase(t, tx, "move the links", rehoming.queueRehomed)
	writePhase(t, tx, "record the links of the comment", recording.queueBlockRefs)

	rows, err = tx.Query(ctx, `select format('%s: %s under %s', written, count(*), mode) from key_checks group by written, mode order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	checked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"block_refs update: 200 under auto", "comment_block_refs insert: 100 under auto", "document_blocks update: 100 under auto"}
	if !slices.Equal(checked, want) {
		t.Errorf("the keys of the written rows are checked under %q, want %q", checked, want)
	}
}

func writePhase(t *testing.T, tx pgx.Tx, what string, queue func(*store.WriteBatch)) {
	t.Helper()
	if err := store.RunWrite(context.Background(), tx, func(b *store.WriteBatch) error {
		queue(b)
		return nil
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}
