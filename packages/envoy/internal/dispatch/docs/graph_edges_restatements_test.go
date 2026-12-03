package docs

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// graphEdgesMigrations is where the migrations that state the edge views are, and
// graphEdgesFirstStoreRestatement the first statement of graph_edges whose tuple arm reads the
// store: store.GraphEdgesView is held below to answering every row each statement from it on
// answers.
const (
	graphEdgesMigrations            = "../store/migrations"
	graphEdgesFirstStoreRestatement = "20261109215947"
)

// graphEdgesViewStatement opens the statement that creates store.GraphEdgesView.
const graphEdgesViewStatement = "create view " + store.GraphEdgesView + " "

// restatedViewName is the view a restatement's own statement is created as beside graph_edges.
func restatedViewName(file string) string {
	version, _, _ := strings.Cut(file, "_")
	return "restated_" + version
}

// graphEdgesRestatements is every migration from graphEdgesFirstStoreRestatement on that states
// graph_edges, in the order a database applies them, read from the migrations themselves rather
// than from a list, so a restatement a later change adds is held the day it lands.
func graphEdgesRestatements(t *testing.T) []string {
	t.Helper()
	return migrationsStating(t, graphEdgesStatement, graphEdgesFirstStoreRestatement)
}

// migrationsStating is every timestamped migration from the version from on whose text holds
// statement, in the order a database applies them.
func migrationsStating(t *testing.T, statement, from string) []string {
	t.Helper()
	entries, err := os.ReadDir(graphEdgesMigrations)
	if err != nil {
		t.Fatalf("read the migrations: %v", err)
	}
	timestamped := regexp.MustCompile(`^\d{14}_.*\.up\.sql$`)
	var stating []string
	for _, entry := range entries {
		name := entry.Name()
		if !timestamped.MatchString(name) || name[:14] < from {
			continue
		}
		text, err := os.ReadFile(filepath.Join(graphEdgesMigrations, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(text), statement) {
			stating = append(stating, name)
		}
	}
	return stating
}

// store.GraphEdgesView is a view of its own beside graph_edges, which every statement of
// graph_edges replaced whole: an arm or a test an earlier statement added lasts in the view only
// where the view states it again. Over one store and one set of tables that exercises every arm -
// the documents, comments, message and ask the cutover fixture writes (seedGraphEdgeFixture), the
// asks and followers of the asks fixture (seedAskArmsFixture), the mentions of a person, an
// agent's session and a role out of a document's block, a comment and a message, and an issue's
// child, its blocking issue and its components - each statement of graph_edges from the store's
// first on but the last, which graph_edges is, is created as a view beside it, and at each of
// three readings - before the backfill, with one document's store unwritten and the rows written
// before the store unmarked; after it; and beside rows the previous release wrote - the test
// holds:
//   - store.GraphEdgesView answers every row graph_edges and each of those statements answers, as
//     often, with its time and its causing write: the view dropped no arm of any of them;
//   - across the three readings every arm of store.GraphEdgesView and of graph_edges answers a
//     row, so the comparison passes over no arm the fixture left empty.
//
// It holds as well that graph_edges stays as the release before left it: exactly one migration
// creates store.GraphEdgesView, its version is the view's own name's, and it dates after every
// statement of graph_edges.
func TestGraphEdgesAnswersEveryRowEachRestatementOfItAnswered(t *testing.T) {
	database, service := blockIndexService(t)
	ctx := context.Background()

	created := migrationsStating(t, graphEdgesViewStatement, "")
	if len(created) != 1 {
		t.Fatalf("the migrations %v create %s, want exactly one", created, store.GraphEdgesView)
	}
	if version := strings.TrimPrefix(store.GraphEdgesView, "graph_edges_"); created[0][:14] != version {
		t.Fatalf("%s creates %s, want the migration of the view's own version, %s", created[0], store.GraphEdgesView, version)
	}
	restated := graphEdgesRestatements(t)
	if len(restated) == 0 {
		t.Fatalf("no migration from %s on states graph_edges", graphEdgesFirstStoreRestatement)
	}
	if last := restated[len(restated)-1]; last[:14] >= created[0][:14] {
		t.Fatalf("%s states graph_edges at or after %s, which creates %s: graph_edges must stay as the release before left it",
			last, created[0], store.GraphEdgesView)
	}
	earlier := restated[:len(restated)-1]
	older := []string{"graph_edges"}
	for _, file := range earlier {
		createViewFrom(t, database, filepath.Join(graphEdgesMigrations, file), restatedViewName(file))
		older = append(older, restatedViewName(file))
	}
	t.Logf("%s is %s's, graph_edges %s's; held to %v", store.GraphEdgesView, created[0], restated[len(restated)-1], older)

	fixture := seedGraphEdgeFixture(t, database, service)
	seedAskArmsFixture(t, database, service)
	seedIdentityMentions(t, database, service)
	seedStructuralRows(t, database)
	unwriteTheStoreOfADocument(t, database, graphEdgeLegacyRefKey)

	views := []string{store.GraphEdgesView, "graph_edges"}
	arms := make(map[string][]movedArm, len(views))
	answered := make(map[string][]int, len(views))
	for _, view := range views {
		for index, arm := range readViewArms(t, database, view) {
			arms[view] = append(arms[view], movedArm{place: index + 1, graphEdgesArm: arm})
		}
		answered[view] = make([]int, len(arms[view]))
	}

	for _, reading := range []struct {
		stage string
		first func()
	}{
		{stage: "before the backfill"},
		{stage: "after the backfill", first: func() {
			if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
				t.Fatalf("backfill the store: %v", err)
			}
		}},
		{stage: "beside rows the previous release wrote", first: func() { writeAsThePreviousRelease(t, database, fixture) }},
	} {
		if reading.first != nil {
			reading.first()
		}
		view := graphEdgeRows(t, database, store.GraphEdgesView)
		if len(view) == 0 {
			t.Fatalf("%s: %s answers no row, so this test would prove nothing", reading.stage, store.GraphEdgesView)
		}
		viewCounts := edgeCounts(view)
		for _, name := range older {
			for row, count := range edgeCounts(graphEdgeRows(t, database, name)) {
				if viewCounts[row] < count {
					t.Errorf("%s: %q: %s answers it %d times, and %s %d: the view dropped what that statement answers",
						reading.stage, row, name, count, store.GraphEdgesView, viewCounts[row])
				}
			}
		}
		// An arm that has answered a row at an earlier reading is held already.
		for _, view := range views {
			for index, arm := range arms[view] {
				if answered[view][index] > 0 {
					continue
				}
				answered[view][index] += len(armAnswers(t, database, arm))
			}
		}
	}
	for _, view := range views {
		for index, arm := range arms[view] {
			if answered[view][index] == 0 {
				t.Errorf("arm %d of %s (%s) answers no row at any reading, so the comparison holds it to nothing:\n%s",
					arm.place, view, arm.relation, arm.text)
			}
		}
	}
}

// seedIdentityMentions writes a mention of each identity kind the identity arm answers, through
// the paths that write one: a document of CORE-1 whose block names a person, an agent's session
// and a role, indexed by the block-index tick, and a comment and a message on CORE-1 whose bodies
// name the same three, each indexed in its write's own transaction as this build indexes it.
func seedIdentityMentions(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	const body = "Over to dispatch://person/person-1@example.com, dispatch://agent/session-1 and dispatch://role/reviewer.\n"
	document := createOwedDocument(t, database, service, "CORE-1", "", "identities", "# Identities\n\n"+body, "")
	settle(t, database, document)
	if ticks := drainBlockIndex(t, service, "the document naming identities"); ticks < 2 {
		t.Fatal("the fixture indexed no document naming identities")
	}
	writeCommentAsThisBuild(t, database, graphstore.CommentPointers{}, body)
	writeMessageAsThisBuild(t, database, "", "", body)
}

// seedStructuralRows writes the rows of the arms no item writer fills: CORE-2 a child of CORE-1
// and blocked by it, and a component tree of CORE that CORE-1 affects.
func seedStructuralRows(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set parent_key = 'CORE-1' where key = 'CORE-2';
		insert into issue_links (issue_key, kind, target_key) values ('CORE-2', 'blocked_by', 'CORE-1');
		with source as (
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('CORE', 'acme/core', 'main', 1, '{"kind":"user","id":"alice"}') returning id
		), snapshot as (
			insert into architecture_snapshots (project_key, commit, files) values ('CORE', 'abc123', '{}'::jsonb) returning id
		)
		insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
		select 'CORE', c.id, c.id, '', c.parent, snapshot.id, source.id
		from source, snapshot, (values ('core', null), ('api', 'core')) c (id, parent);
		insert into component_depends (project_key, from_id, to_id) values ('CORE', 'api', 'core');
		insert into issue_components (issue_key, mode) values ('CORE-1', 'explicit');
		insert into issue_component_members (issue_key, project_key, component_id) values ('CORE-1', 'CORE', 'core');
	`); err != nil {
		t.Fatalf("seed the structural rows: %v", err)
	}
}
