//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func claimPointing(id, serves, body string) string {
	return ":::claim{#" + id + " serves=\"" + serves + "\"}\n" + body + "\n:::\n"
}

func seedPointerAttribute(t *testing.T, database *store.Store, typeName, attrName string, targets []string) {
	t.Helper()
	updatePointerTargets(t, database, typeName, attrName, targets)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('supertag', $1, 'supertag', 'project', 'live', '{}'::jsonb, now(), '{"kind":"system","id":"block-schema-seed"}', 0)
		on conflict (kind, id) do nothing`, typeName); err != nil {
		t.Fatalf("seed the %s supertag node: %v", typeName, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		select 'attribute', $1, 'attribute_of', 'supertag', $2, now(), '{"kind":"system","id":"block-schema-seed"}', 0, null, true
		where not exists (
			select 1 from graph_tuples held
			where held.from_kind = 'attribute' and held.from_id = $1 and held.kind = 'attribute_of'
			  and held.to_kind = 'supertag' and held.to_id = $2 and held.source_event = 0 and held.asserted)`,
		typeName+"/"+attrName, typeName); err != nil {
		t.Fatalf("tie the %s/%s attribute to its supertag: %v", typeName, attrName, err)
	}
}

func updatePointerTargets(t *testing.T, database *store.Store, typeName, attrName string, targets []string) {
	t.Helper()
	attributes := map[string]any{"kind": "block[]", "name": attrName, "store_name": attrName, "position": 0}
	if targets != nil {
		attributes["targets"] = targets
	}
	encoded, err := json.Marshal(attributes)
	if err != nil {
		t.Fatalf("encode the %s/%s attribute: %v", typeName, attrName, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('attribute', $1, 'attribute', 'project', 'live', $2, now(), '{"kind":"system","id":"block-schema-seed"}', 0)
		on conflict (kind, id) do update set attributes = excluded.attributes`,
		typeName+"/"+attrName, encoded); err != nil {
		t.Fatalf("seed the %s/%s attribute node: %v", typeName, attrName, err)
	}
}

func editIndexedDocument(t *testing.T, service *Service, artifactID string, ops ...model.EditOp) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			return err
		}
		result, err := service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "user", ID: "alice"})
		if err == nil && !result.Wrote {
			t.Errorf("the edit of %s wrote no version", artifactID)
		}
		return err
	}); err != nil {
		t.Fatalf("edit %s: %v", artifactID, err)
	}
}

func requireLinksTo(t *testing.T, database *store.Store, stage, nodeID string, want ...string) {
	t.Helper()
	sort.Strings(want)
	for _, reader := range []struct {
		name    string
		limited bool
	}{
		{"owner", false},
		{"limited member", true},
	} {
		var edges []refs.Edge
		var err error
		if !reader.limited {
			edges, err = refs.Edges(context.Background(), database.Pool, model.ServerReader, refs.Query{Direction: "in", Kind: "block", ID: nodeID})
		} else {
			err = pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(context.Background(), `set local role dispatch_app`); err != nil {
					return err
				}
				if err := store.SetViewer(context.Background(), tx, store.Viewer{Person: "bob", Sees: []string{"CORE"}}); err != nil {
					return err
				}
				var readErr error
				bob := model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Restricted: true, AnyPrivate: true, Sees: []string{"CORE"}}}
				edges, readErr = refs.Edges(context.Background(), tx, bob, refs.Query{Direction: "in", Kind: "block", ID: nodeID})
				return readErr
			})
		}
		if err != nil {
			t.Fatalf("%s (%s): read the links to %s: %v", stage, reader.name, nodeID, err)
		}
		got := make([]string, len(edges))
		for index, edge := range edges {
			got[index] = edge.Kind + " " + edge.Node.ID
		}
		sort.Strings(got)
		if len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
			t.Fatalf("%s (%s): links to %s = %q, want %q", stage, reader.name, nodeID, got, want)
		}
	}
}

type pointerRow struct {
	BlockID, Kind, ToKind, ToID string
	ToTypes                     []string
	CreatedVersion              int
	CreatedAt                   time.Time
	SourceSeq                   *int64
}

func pointerRowsOf(t *testing.T, database *store.Store, artifactID string) []pointerRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, kind, to_kind, to_id, to_types, created_version, created_at, source_seq
		from block_refs where artifact_id = $1 order by block_id, kind, to_kind, to_id
	`, artifactID)
	if err != nil {
		t.Fatalf("read block_refs: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pointerRow, error) {
		var pointer pointerRow
		err := row.Scan(&pointer.BlockID, &pointer.Kind, &pointer.ToKind, &pointer.ToID, &pointer.ToTypes, &pointer.CreatedVersion, &pointer.CreatedAt, &pointer.SourceSeq)
		return pointer, err
	})
	if err != nil {
		t.Fatalf("scan block_refs: %v", err)
	}
	return found
}

func requirePublishedByTheReconciliation(t *testing.T, database *store.Store, artifactID string, version int, after int64, written, again []pointerRow) {
	t.Helper()
	for _, row := range written {
		if row.SourceSeq != nil {
			t.Fatalf("the version write stored the %s row of block %s to %s:%s with source_seq %d, want none: the write records no event",
				row.Kind, row.BlockID, row.ToKind, row.ToID, *row.SourceSeq)
		}
	}
	type reconciliationEvent struct {
		ID      int64
		Type    string
		Payload string
	}
	rows, err := database.Pool.Query(context.Background(), `
		select id, type, payload::text from events where id > $1 and payload->>'artifact_id' = $2 order by id
	`, after, artifactID)
	if err != nil {
		t.Fatalf("read the events the reconciliation appended for %s: %v", artifactID, err)
	}
	appended, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reconciliationEvent, error) {
		var event reconciliationEvent
		err := row.Scan(&event.ID, &event.Type, &event.Payload)
		return event, err
	})
	if err != nil {
		t.Fatalf("scan the events the reconciliation appended for %s: %v", artifactID, err)
	}
	if len(appended) != 1 {
		t.Fatalf("the reconciliation appended %d event(s) for %s, %+v, want its one references.published", len(appended), artifactID, appended)
	}
	published := appended[0]
	if published.Type != "references.published" {
		t.Fatalf("the reconciliation appended event %d of type %q for %s, want references.published", published.ID, published.Type, artifactID)
	}
	var payload model.ReferencesPublishedEventPayload
	if err := json.Unmarshal([]byte(published.Payload), &payload); err != nil {
		t.Fatalf("decode the payload of references.published %d: %v", published.ID, err)
	}
	if payload.ArtifactID != artifactID || payload.Version != version {
		t.Fatalf("the reconciliation's references.published %d names version %d of %s, want version %d of %s",
			published.ID, payload.Version, payload.ArtifactID, version, artifactID)
	}
	unstamped := make([]pointerRow, len(again))
	for index, row := range again {
		if row.SourceSeq == nil || *row.SourceSeq != published.ID {
			got := "null"
			if row.SourceSeq != nil {
				got = fmt.Sprint(*row.SourceSeq)
			}
			t.Fatalf("after the reconciliation the %s row of block %s to %s:%s has source_seq %s, want the reconciliation's references.published %d",
				row.Kind, row.BlockID, row.ToKind, row.ToID, got, published.ID)
		}
		row.SourceSeq = nil
		unstamped[index] = row
	}
	if !reflect.DeepEqual(unstamped, written) {
		t.Fatalf("block_refs after the reconciliation, source_seq aside, = %#v, want the version write's %#v", unstamped, written)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestATargetsChangeReachesStoredPointersAtOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	database, service := blockIndexService(t)
	seedPointerAttribute(t, database, "claim", "serves", []string{"requirement"})
	target := writeIndexedDocument(t, database, service, "target", ":::requirement{#r1}\nA requirement.\n:::\n")
	writeIndexedDocument(t, database, service, "checks", claimPointing("c1", "dispatch://CORE-1/artifact/target#b-r1", "It holds."))
	requireLinksTo(t, database, "pointing at a requirement", "CORE-1/target#r1", "serves CORE-1/checks#c1")

	editIndexedDocument(t, service, target, model.EditOp{Op: "retype", Block: "r1", Type: "callout"})
	requireLinksTo(t, database, "r1 retyped to a callout", "CORE-1/target#r1")

	updatePointerTargets(t, database, "claim", "serves", []string{"requirement", "callout"})
	requireLinksTo(t, database, "serves now allowing callouts, checks.md not re-indexed", "CORE-1/target#r1", "serves CORE-1/checks#c1")

	updatePointerTargets(t, database, "claim", "serves", []string{"requirement"})
	requirePointerTargets(t, database, "serves back at requirements alone", "CORE-1/checks#c1", "serves", []string{"requirement"})
	requireLinksTo(t, database, "serves back at requirements alone", "CORE-1/target#r1")

	stateAttributeOf(t, database, "claim", "serves", false)
	requirePointerTargets(t, database, "the attribute_of retracted", "CORE-1/checks#c1", "serves", nil)
	requireLinksTo(t, database, "the attribute_of retracted", "CORE-1/target#r1", "serves CORE-1/checks#c1")

	stateAttributeOf(t, database, "claim", "serves", true)
	requirePointerTargets(t, database, "the attribute_of asserted again", "CORE-1/checks#c1", "serves", []string{"requirement"})
	requireLinksTo(t, database, "the attribute_of asserted again", "CORE-1/target#r1")

	if _, err := database.Pool.Exec(context.Background(),
		`update graph_nodes set state = 'gone' where kind = 'attribute' and id = 'claim/serves'`); err != nil {
		t.Fatalf("end the claim/serves attribute: %v", err)
	}
	requirePointerTargets(t, database, "the attribute gone", "CORE-1/checks#c1", "serves", nil)
	requireLinksTo(t, database, "the attribute gone", "CORE-1/target#r1", "serves CORE-1/checks#c1")
}

//nolint:paralleltest // it installs pmdoc's process-wide block schema from the store.
func TestASaveKeepsTheLinksOfAFieldThatANewerBlockSchemaAdds(t *testing.T) {
	const field = "covers"
	if _, declared := graphstore.DeclaredLink(field); declared {
		t.Fatalf("graphstore declares %q, so this test needs the name of a field that no build has", field)
	}
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database, service := blockIndexService(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		with added as (
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select kind, 'requirement/' || $1, supertag, visibility, state,
			       attributes || jsonb_build_object('name', $1::text, 'store_name', $1::text, 'position', (
			           select count(*) from graph_nodes where kind = 'attribute' and id like 'requirement/%')), made_at, made_by, source_event
			from graph_nodes where kind = 'attribute' and id = 'check/serves'
			returning id
		)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		select from_kind, added.id, kind, to_kind, 'requirement', at, who, source_event, legacy_source_seq, asserted
		from graph_tuples, added where kind = 'attribute_of' and from_id = 'check/serves'`, field); err != nil {
		t.Fatalf("add %q to the store's block schema: %v", field, err)
	}
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's block schema: %v", err)
	}
	if !slices.Contains(pmdoc.LinkKinds(), field) {
		t.Fatalf("the installed block schema's link fields are %q, want %q among them", pmdoc.LinkKinds(), field)
	}

	writeIndexedDocument(t, database, service, "target", ":::requirement{#r1}\nA requirement.\n:::\n")
	covering := writeIndexedDocument(t, database, service, "covering",
		":::requirement{#r2 covers=\"dispatch://CORE-1/artifact/target#b-r1\"}\nA wider requirement.\n:::\n")
	requireLinksTo(t, database, "a save that uses the field", "CORE-1/target#r1", "covers CORE-1/covering#r2")

	editIndexedDocument(t, service, covering, model.EditOp{Op: "delete", Block: "r2"})
	requireLinksTo(t, database, "a save without the block", "CORE-1/target#r1")
}

func stateAttributeOf(t *testing.T, database *store.Store, typeName, attrName string, asserted bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the attribute_of write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: "attribute", FromID: typeName + "/" + attrName, Kind: graphseedtest.Link("attribute_of"), ToKind: "supertag", ToID: typeName,
		At: time.Now(), Who: model.Actor{Kind: "system", ID: "block-schema-seed"}, SourceEvent: graphstore.NoEvent, Asserted: asserted,
	}}); err != nil {
		t.Fatalf("state the attribute_of of %s/%s %t: %v", typeName, attrName, asserted, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the attribute_of write: %v", err)
	}
}

func requirePointerTargets(t *testing.T, database *store.Store, stage, nodeID, attribute string, want []string) {
	t.Helper()
	for _, reader := range []struct {
		name    string
		limited bool
	}{
		{"owner", false},
		{"limited member", true},
	} {
		var targets []string
		var err error
		if !reader.limited {
			err = database.Pool.QueryRow(context.Background(),
				`select block_pointer_targets($1, $2)`, nodeID, attribute).Scan(&targets)
		} else {
			err = pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(context.Background(), `set local role dispatch_app`); err != nil {
					return err
				}
				if err := store.SetViewer(context.Background(), tx, store.Viewer{Person: "bob", Sees: []string{"CORE"}}); err != nil {
					return err
				}
				return tx.QueryRow(context.Background(),
					`select block_pointer_targets($1, $2)`, nodeID, attribute).Scan(&targets)
			})
		}
		if err != nil {
			t.Fatalf("%s (%s): read the targets of %s's %s: %v", stage, reader.name, nodeID, attribute, err)
		}
		if !reflect.DeepEqual(targets, want) {
			t.Fatalf("%s (%s): block_pointer_targets(%s, %s) = %#v, want %#v", stage, reader.name, nodeID, attribute, targets, want)
		}
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestABrowserWrittenPointerToADisallowedTypeIsStoredAndNotListed(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	database, service := blockIndexService(t)
	seedPointerAttribute(t, database, "claim", "serves", []string{"requirement"})
	target := writeIndexedDocument(t, database, service, "target", ":::callout{#k1 kind=\"note\" title=\"\"}\nA callout.\n:::\n")
	checks := writeIndexedDocument(t, database, service, "checks", "First.\n")

	browserReplaceText(t, service, checks, claimPointing("c1", "dispatch://CORE-1/artifact/target#b-k1", "It holds."), model.Actor{Kind: "user", ID: "bob"})
	waitForLandedAppends(t, service, checks)
	state := service.room(checks)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(checks, generation)

	var versions int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, checks).Scan(&versions); err != nil {
		t.Fatalf("count the versions of checks.md: %v", err)
	}
	state.mu.Lock()
	failed, failures := state.failed, state.settleFailures
	state.mu.Unlock()
	if versions != 2 || failed != nil || failures != 0 {
		t.Fatalf("settlement wrote %d versions (failed %v, %d failures), want version 2 and no failure", versions, failed, failures)
	}
	var stored []pointerRow
	for _, row := range pointerRowsOf(t, database, checks) {
		stored = append(stored, pointerRow{BlockID: row.BlockID, Kind: row.Kind, ToKind: row.ToKind, ToID: row.ToID, ToTypes: row.ToTypes, CreatedVersion: row.CreatedVersion})
	}
	if want := []pointerRow{{BlockID: "c1", Kind: "serves", ToKind: "block", ToID: "CORE-1/target#k1", ToTypes: []string{"requirement"}, CreatedVersion: 2}}; !reflect.DeepEqual(stored, want) {
		t.Fatalf("block_refs of checks.md = %#v, want %#v", stored, want)
	}
	requireLinksTo(t, database, "pointing at a callout", "CORE-1/target#k1")

	editIndexedDocument(t, service, target, model.EditOp{Op: "retype", Block: "k1", Type: "requirement"})
	requireLinksTo(t, database, "k1 retyped to a requirement", "CORE-1/target#k1", "serves CORE-1/checks#c1")
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestTheReconciliationIndexesTheSamePointersAsTheVersionWrite(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	database, service := blockIndexService(t)
	writeIndexedDocument(t, database, service, "target", ":::requirement{#r1}\nA requirement.\n:::\n")
	const r1 = "dispatch://CORE-1/artifact/target#b-r1"
	checks := writeIndexedDocument(t, database, service, "checks", claimPointing("c1", r1, "It holds, per "+r1+".")+"\nSee dispatch://CORE-2.\n")
	paragraph := holderOf(t, service, checks, "It holds, per")
	other := holderOf(t, service, checks, "See dispatch://CORE-2")

	written := pointerRowsOf(t, database, checks)
	kinds := make([]string, len(written))
	for index, row := range written {
		toTypes := "null"
		if row.ToTypes != nil {
			toTypes = fmt.Sprint(row.ToTypes)
		}
		kinds[index] = row.Kind + " " + row.BlockID + " " + row.ToID + " " + toTypes
	}
	want := []string{
		"serves c1 CORE-1/target#r1 [requirement]",
		"mentions " + paragraph + " CORE-1/target#r1 null",
		"mentions " + other + " CORE-2 null",
	}
	sort.Strings(kinds)
	sort.Strings(want)
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("block_refs the version write stored = %q, want %q", kinds, want)
	}

	if _, err := database.Pool.Exec(context.Background(), `update document_block_versions set version = null where artifact_id = $1`, checks); err != nil {
		t.Fatalf("mark checks.md owed: %v", err)
	}
	settle(t, database, checks)
	before := latestEventID(t, database)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("block index tick = %#v, want checks.md indexed", tick)
	}
	if at := blockIndexAt(t, database, checks); at == nil || *at != 1 {
		t.Fatalf("checks.md indexed at %v, want version 1", at)
	}
	requirePublishedByTheReconciliation(t, database, checks, 1, before, written, pointerRowsOf(t, database, checks))
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARepeatedBlockIDWritesPointersOnlyFromItsNode(t *testing.T) {
	const (
		r1 = "dispatch://CORE-1/artifact/target#b-r1"
		r2 = "dispatch://CORE-1/artifact/target#b-r2"
	)
	for _, test := range []struct {
		name     string
		markdown string
		repeat   func(t *testing.T, service *Service, checks string, tree *pmdoc.Node) string
		want     func(id string) []string
	}{
		{
			name:     "a paragraph, then a claim",
			markdown: "Per " + r1 + ".\n\n" + claimPointing("c1", r1, "It holds."),
			repeat: func(t *testing.T, service *Service, checks string, tree *pmdoc.Node) string {
				paragraph := holderOf(t, service, checks, "Per ")
				tree.Children[1].Attrs.BlockID = pmdoc.Some(paragraph)
				return paragraph
			},
			want: func(id string) []string { return []string{"mentions " + id + " CORE-1/target#r1"} },
		},
		{
			name:     "a claim, then a claim",
			markdown: claimPointing("c1", r1, "It holds.") + "\n" + claimPointing("c2", r2, "So does this."),
			repeat: func(t *testing.T, service *Service, checks string, tree *pmdoc.Node) string {
				tree.Children[1].Attrs.BlockID = pmdoc.Some("c1")
				return "c1"
			},
			want: func(id string) []string { return []string{"serves " + id + " CORE-1/target#r1"} },
		},
		{
			name:     "a list item, then a claim",
			markdown: "- An item.\n\n" + claimPointing("c1", r1, "It holds."),
			repeat: func(t *testing.T, service *Service, checks string, tree *pmdoc.Node) string {
				tree.Children[0].Children[0].Attrs.BlockID = pmdoc.Some("c1")
				tree.Children[1].Attrs.Block["serves"] = []string{r2}
				return "c1"
			},
			want: func(id string) []string { return []string{"serves " + id + " CORE-1/target#r2"} },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
			database, service := blockIndexService(t)
			writeIndexedDocument(t, database, service, "target", ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n")
			checks := writeIndexedDocument(t, database, service, "checks", test.markdown)
			var id string
			editLiveTree(t, service, checks, func(tree *pmdoc.Node) *pmdoc.Node {
				id = test.repeat(t, service, checks, tree)
				return tree
			})
			if err := joinedWrite(service, func(ctx context.Context) error {
				result, err := service.SnapshotVersion(ctx, checks, model.Actor{Kind: "user", ID: "bob"})
				if err == nil && !result.Wrote {
					t.Errorf("the repeated id wrote no version of checks.md")
				}
				return err
			}); err != nil {
				t.Fatalf("write the version repeating %s: %v", id, err)
			}
			var markdown string
			if err := database.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 and number = 2`, checks).Scan(&markdown); err != nil {
				t.Fatalf("read version 2 of checks.md: %v", err)
			}
			if !strings.Contains(markdown, ":::claim{#"+id+" ") {
				t.Fatalf("version 2 of checks.md = %q, want a claim repeating the id %s", markdown, id)
			}
			requireRows := func(stage string) {
				t.Helper()
				var stored []string
				for _, row := range pointerRowsOf(t, database, checks) {
					stored = append(stored, row.Kind+" "+row.BlockID+" "+row.ToID)
				}
				if want := test.want(id); !reflect.DeepEqual(stored, want) {
					t.Fatalf("%s: block_refs of checks.md = %q, want %q", stage, stored, want)
				}
			}
			requireRows("the version write")

			if _, err := database.Pool.Exec(context.Background(), `update document_block_versions set version = null where artifact_id = $1`, checks); err != nil {
				t.Fatalf("mark checks.md owed: %v", err)
			}
			settle(t, database, checks)
			if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
				t.Fatalf("block index tick = %#v, want checks.md indexed", tick)
			}
			requireRows("the reconciliation")
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestATypedBlockIDReadsBackFromTheMarkdownAsTheTreeHoldsIt(t *testing.T) {
	const r1 = "dispatch://CORE-1/artifact/target#b-r1"
	for _, test := range []struct{ name, id, written string }{
		{name: "an id holding a space", id: "a b", written: "a b"},
		{name: "an id holding U+0000", id: "c\x00d", written: "c\uFFFDd"},
	} {
		t.Run(test.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
			database, service := blockIndexService(t)
			writeIndexedDocument(t, database, service, "target", ":::requirement{#r1}\nOne.\n:::\n")
			checks := writeIndexedDocument(t, database, service, "checks", claimPointing("c1", r1, "It holds."))
			editLiveTree(t, service, checks, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[0].Attrs.BlockID = pmdoc.Some(test.id)
				return tree
			})
			if err := joinedWrite(service, func(ctx context.Context) error {
				result, err := service.SnapshotVersion(ctx, checks, model.Actor{Kind: "user", ID: "bob"})
				if err == nil && !result.Wrote {
					t.Errorf("the claim's new id wrote no version of checks.md")
				}
				return err
			}); err != nil {
				t.Fatalf("write the version giving the claim the id %q: %v", test.id, err)
			}
			written := pointerRowsOf(t, database, checks)
			var stored []string
			for _, row := range written {
				stored = append(stored, row.Kind+" "+row.BlockID+" "+row.ToID)
			}
			if want := []string{"serves " + test.written + " CORE-1/target#r1"}; !reflect.DeepEqual(stored, want) {
				t.Fatalf("the version write: block_refs of checks.md = %q, want %q", stored, want)
			}

			if _, err := database.Pool.Exec(context.Background(), `update document_block_versions set version = null where artifact_id = $1`, checks); err != nil {
				t.Fatalf("mark checks.md owed: %v", err)
			}
			settle(t, database, checks)
			before := latestEventID(t, database)
			if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
				t.Fatalf("block index tick = %#v, want checks.md indexed", tick)
			}
			requirePublishedByTheReconciliation(t, database, checks, 2, before, written, pointerRowsOf(t, database, checks))

			var markdown string
			if err := database.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 and number = 2`, checks).Scan(&markdown); err != nil {
				t.Fatalf("read version 2 of checks.md: %v", err)
			}
			read, err := pmdoc.ParseRendering(markdown)
			if err != nil {
				t.Fatalf("version 2 of checks.md = %q, which does not read back: %v", markdown, err)
			}
			if id, held := read.Children[0].Attrs.BlockID.Get(); !held || id != test.written {
				t.Fatalf("version 2 of checks.md = %q, whose claim reads back with id %q, want %q", markdown, id, test.written)
			}
		})
	}
}
