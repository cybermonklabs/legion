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
)

// ownerRuleAsks is how many asks of no project the owner-rule fixture adds: more than the ask arm's
// candidate limit (searchWindowCandidates windows), each with one window.
const ownerRuleAsks = searchWindowCandidates + 100

// ownerRuleReadableAsks is how many asks HOME holds, each readable to the reader.
const ownerRuleReadableAsks = 30

const ownerRuleReadableSession = "owner-rule-readable-session"

func ownerRuleBaseFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "readable asks with prefix-near decoys for the owner-rule fixture and its twin",
		Fill: func(_ context.Context, database *store.Store) error {
			options := walkTwinServerOptions(t, database, nil)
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
			seedExec(t, database, "the session-project fill completed", `
				insert into session_projects_filled (filled_at)
				select now() where not exists (select 1 from session_projects_filled)`)
			seedExec(t, database, "the readable conversation's project", `
				insert into session_projects (session_id, project_key) values ($1, 'HOME')`, ownerRuleReadableSession)
			seedExec(t, database, "the readable conversation's proved owner", `
				insert into session_owners (session_id, login) values ($1, $2)`, ownerRuleReadableSession, walkTwinReader)
			seedExec(t, database, "readable asks of no project before the twin copy", `
				with file as (
					insert into artifacts (session_id, slug, name, kind, created_by)
					values ($1, 'readable-chart', 'readable-chart.png', 'image',
						jsonb_build_object('kind', 'session', 'id', $1::text))
					returning id
				), written as (
					insert into asks (artifact_id, author, question)
					select file.id, '{"kind":"user","id":"alice"}', 'Readable meridian gauge ' || n || '?'
					from file cross join generate_series(1, $2::int) n
					returning id, question
				)
				insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
				select 'ask_part', 'ask/' || k.id || '#b1', k.question, md5(k.id::text), md5(k.id::text), $3,
					`+pairVectorSQL("1", "3 + (row_number() over (order by k.id))::int", "0.80 - 0.0001 * (row_number() over (order by k.id))")+`,
					now(), array['b1'] from written k`,
				ownerRuleReadableSession, ownerRuleReadableAsks, walkTwinEmbedder{}.Identity())
			buildWalkTwinSharedGraph(t, database)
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

func TestAsksOfNoProjectItsReaderMayNotReadTakeNoPlaceInTheAskArm(t *testing.T) {
	t.Parallel()
	filled := ownerRuleBaseFilled(t)
	fixture, twin := newWalkTwinWorld(t, "fixture", filled), newWalkTwinWorld(t, "twin", filled)
	rows, err := twin.database.Pool.Query(t.Context(), `select 'ask ' || k.id
		from asks k join artifacts a on a.id = k.artifact_id where a.session_id = $1`, ownerRuleReadableSession)
	if err != nil {
		t.Fatalf("read the readable asks of no project: %v", err)
	}
	readable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(readable) != ownerRuleReadableAsks {
		t.Fatalf("read %d readable asks of no project (%v), want %d", len(readable), err, ownerRuleReadableAsks)
	}
	baseline := twin.meaningList(t, ownerRuleForms()[0].target, false)
	if !slices.ContainsFunc(baseline.named, func(item string) bool { return slices.Contains(readable, item) }) {
		t.Fatalf("the reader answers %v without a readable ask of no project while PRIV is private", baseline.named)
	}
	fixture.hidden = addAsksOfNoProject(t, fixture.database)
	for _, form := range ownerRuleForms() {
		got := fixture.meaningList(t, form.target, false)
		want := twin.meaningList(t, form.target, false)
		if got.exact != want.exact {
			t.Errorf("the ask arm, %s, answered\n  %s\nwhere the twin answered\n  %s", form.name, got.exact, want.exact)
		}
	}

	t.Run("control: the asks of no project made readable lead the reader's list", func(t *testing.T) {
		accessWrite(t, fixture.database, "make PRIV public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, fixture.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		answer := fixture.meaningList(t, ownerRuleForms()[0].target, false)
		if len(answer.named) == 0 || !slices.Contains(fixture.hidden, answer.named[0]) {
			t.Errorf("the ask arm answers %v once PRIV is public, want an ask of no project first", answer.named)
		}
	})
}
