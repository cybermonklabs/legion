package api

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// ownerRuleAsks is how many asks of no project the owner-rule fixture adds: more than the ask arm's
// candidate limit (searchWindowCandidates windows), each with one window.
const ownerRuleAsks = searchWindowCandidates + 100

// ownerRuleReadableAsks is how many asks HOME holds, each readable to the reader.
const ownerRuleReadableAsks = 30

// ownerRuleBaseFilled is the template the owner-rule fixture and its twin copy: HOME's host issue
// and ownerRuleReadableAsks asks on it, every window embedded by walkTwinEmbedder, a partition of
// meaning_vectors with its graph for each project, and PRIV, private to alice, which makes the
// owner rule of a row of no project admit no open reader.
func ownerRuleBaseFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "the readable asks the owner-rule fixture and its twin copy (writeOwnerRuleBase)",
		Fill: func(_ context.Context, database *store.Store) error {
			options := walkTwinServerOptions(t, database, nil, nil)
			options.searchItemsWorkerRuns = false
			handler, deps, served, stop := newStoppableTestServer(t, options)
			defer stop()
			home := createInteractionIssue(t, handler, "HOME", "Home thread", "").Key
			for n := range ownerRuleReadableAsks {
				createSearchAsk(t, handler, home, fmt.Sprintf("Is meridian gauge %d steady?", n+1), "Yes", "No")
			}
			createInteractionIssue(t, handler, "PRIV", "Private thread", "")
			makeProjectPrivate(t, database, deps, "PRIV")
			seedMember(t, database, deps, walkTwinReader, "full", "")
			awaitBackgroundWrites(t, served)
			windowOwedOwners(t, deps)
			processAllPending(t, database, walkTwinEmbedder{})
			drainSearchItems(t, context.Background(), database)
			recordEmbeddingProjectKeyFill(t, database, true)
			buildWalkTwinGraphs(t, database, "HOME", "PRIV")
			return nil
		},
	}
}

// addAsksOfNoProject writes ownerRuleAsks asks of no project on an agent conversation's file, which
// no route makes, seeded as TestASearchReadsARowOfNoProjectByItsOwnersRule seeds one, each with a
// window nearer the query than any readable ask. Their owner's rule admits no open reader while
// PRIV is private. It answers them as "ask <id>".
func addAsksOfNoProject(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := t.Context()
	var file string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'chart-png', 'chart.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, conversationSession).Scan(&file); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		insert into asks (artifact_id, author, question)
		select $1::uuid, '{"kind":"user","id":"alice"}', 'Concealed conversation question ' || n || '?'
		  from generate_series(1, $2::int) n
		returning id::text`, file, ownerRuleAsks)
	if err != nil {
		t.Fatalf("store the asks of no project: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != ownerRuleAsks {
		t.Fatalf("stored %d asks of no project (%v), want %d", len(ids), err, ownerRuleAsks)
	}
	seedExec(t, database, "the asks' windows, nearer the query than any readable ask", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select 'ask_part', 'ask/' || k.id || '#b1', k.question, md5(k.id::text), md5(k.id::text), $2,
		       `+pairVectorSQL("1", "3 + (row_number() over (order by k.id))::int", "0.95 - 0.00001 * (row_number() over (order by k.id))")+`,
		       now(), array['b1']
		  from asks k where k.artifact_id = $1::uuid`, file, walkTwinEmbedder{}.Identity())
	named := make([]string, len(ids))
	for index, id := range ids {
		named[index] = "ask " + id
	}
	return named
}

// ownerRuleForms are the searches of the present of the ask arm that read asks of no project, one
// for each meaning statement meaningStatementFor and meaningStatementForSeveral choose for a search
// that names no project: unfiltered, each of q's three filters, and the end of a date window.
func ownerRuleForms() []struct{ name, target string } {
	query := "q=" + walkTwinQuery + "&kind=ask" + fmt.Sprintf("&limit=%d", searchMaxLimit)
	v1, v2 := "/api/v1/search/results?"+query, "/api/v2/search-results?"+query
	return []struct{ name, target string }{
		{"no project", v1},
		{"status set", v1 + "&status=triage"},
		{"author set", v1 + "&author=alice"},
		{"updated_since set", v1 + "&updated_since=2000-01-01T00:00:00Z"},
		{"no project on /api/v2", v2},
		{"a date window's end", v2 + "&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z"},
	}
}

// requireExactNoProjectRead fails t unless the ask arm's read of asks of no project ran, walking
// no graph.
func requireExactNoProjectRead(t *testing.T, what string, nodes []explaintest.Node) {
	t.Helper()
	read := false
	for at, node := range nodes {
		if node.SubplanName != "CTE meaning_ask_none" {
			continue
		}
		read = true
		for _, under := range explaintest.Subtree(nodes, at) {
			if child := nodes[under]; child.Loops > 0 && (walkTwinSharedGraph(child.Index) || walkTwinPartitionGraph.MatchString(child.Index)) {
				t.Errorf("%s: the ask arm's read of asks of no project walked %s", what, child.String())
			}
		}
	}
	if !read {
		t.Errorf("%s: the ask arm read no ask of no project", what)
	}
}

// TestAsksOfNoProjectItsReaderMayNotReadTakeNoPlaceInTheAskArm holds the reader, bob, to the ask
// arm's answers of a twin that never held the asks of no project he may not read: cb-hidden-rows'
// control (i). The fixture and its twin are copies of one template (ownerRuleBaseFilled); the
// fixture alone then gets ownerRuleAsks asks of no project on an agent conversation's file, more
// than the arm's candidate limit, each nearer the query than any of HOME's asks, whose owner's rule
// admits no open reader while PRIV is private. The arm applies that rule before its limit, so in
// each meaning statement of a search that names no project (ownerRuleForms) bob's ask meaning list
// is the twin's, item for item, in order and rank, with the counts. The test explains the ask arm's
// read of its rows of no project, its none item: it read the asks of no project exactly. The
// control makes PRIV public on the fixture: the conversation's asks then lead bob's list.
func TestAsksOfNoProjectItsReaderMayNotReadTakeNoPlaceInTheAskArm(t *testing.T) {
	t.Parallel()
	filled := ownerRuleBaseFilled(t)
	fixture, twin := newWalkTwinWorld(t, "fixture", filled), newWalkTwinWorld(t, "twin", filled)
	fixture.hidden = addAsksOfNoProject(t, fixture.database)
	for _, form := range ownerRuleForms() {
		got, sent := fixture.meaningList(t, form.target, false)
		want, _ := twin.meaningList(t, form.target, false)
		if got.exact != want.exact {
			t.Errorf("the ask arm, %s, answered\n  %s\nwhere the twin answered\n  %s", form.name, got.exact, want.exact)
		}
		items := forcedWalkItems(sent)
		none := slices.IndexFunc(items, func(item forcedWalkItem) bool { return item.kind == "none" && item.graph == "ask" })
		if none < 0 {
			t.Errorf("the ask arm, %s, sent no read of its rows of no project", form.name)
			continue
		}
		statement := explaintest.Statement{SQL: items[none].sent.sql, Args: forcedWalkArgs(items[none].sent.args)}
		requireExactNoProjectRead(t, "the ask arm, "+form.name, fixture.plan(t, statement, false))
	}

	t.Run("control: the asks of no project made readable lead the reader's list", func(t *testing.T) {
		accessWrite(t, fixture.database, "make PRIV public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, fixture.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		answer, _ := fixture.meaningList(t, ownerRuleForms()[0].target, false)
		if len(answer.named) == 0 || !slices.Contains(fixture.hidden, answer.named[0]) {
			t.Errorf("the ask arm answers %v once PRIV is public, want an ask of no project first", answer.named)
		}
	})
}
