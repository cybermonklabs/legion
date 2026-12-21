package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The twin of R5 ("a hidden row changes no count and no rank a reader sees"; the owner's answer,
// "Hidden rows change nothing", dispatch://INFRA-6722/ask/49857515-4783-4c73-a179-9b1019ba3ad6):
// one definition for every kind's meaning arm.
//   - The twin is a file copy of the fixture database taken before the hidden rows' write
//     (storetest.Twin): pgvector draws each HNSW element's level at random, so only a copy of the
//     graph's files holds the same graph.
//   - For a row that leaves the reader's access, the twin removes it by an ordinary delete at the
//     same step, so both carry the same dead graph entries, and the reader's results must be equal
//     in items and order.
//   - For a row added while the reader may not read it, the twin never holds it; the reader's
//     results must be equal, since the row is in no graph the reader walks and in no read before
//     its owner rule.
//   - The partitions the reader walks must hold the same live copies on both sides.
//   - The control leaves one hidden copy in the subject's graph, and the comparison must name it.

// twinRead answers what reader reads from the vector forms of a search of project ("" for every
// project) on database: the arms walk walked and read the comments of no project where noProject
// is true, under the meaning scan's settings and the forced walk's, so the small fixture's walk
// runs through its graph. rewrite, where not nil, rewrites the statement first (a control's
// planted fault).
func twinRead(t *testing.T, database *store.Store, w *vectorArmWorld, reader model.Viewer, project string, walked []string, noProject bool, rewrite func(string) string) statementAnswer {
	t.Helper()
	ctx := context.Background()
	parameters := searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit, viewer: reader}
	statement := parameters.kinds.statements().vectors.meaningScoped
	if project == "" {
		statement = parameters.kinds.statements().vectors.meaningEvery
	}
	if rewrite != nil {
		statement = rewrite(statement)
	}
	reach := meaningVectorReach{walked: map[int][]string{searchDocumentKind: walked, searchCommentKind: walked}, noProject: noProject}
	arguments := append(presentMeaningArguments(t, ctx, database, parameters, queryVector(), w.embedder.Identity()), reach.arguments()...)
	return readStatementAnswer(t, ctx, database, statement, arguments,
		append(searchScanSettings(searchMeaningScan, searchStatementBound), forcedWalkSettings...))
}

// twinPlan answers the executed plan of the vector forms of a search of every project as twinRead
// runs it - reader's viewer, walked walked, the comments of no project read, under the meaning
// scan's and the forced walk's settings - with rewrite applied to the statement where it is not nil.
func twinPlan(t *testing.T, database *store.Store, w *vectorArmWorld, reader model.Viewer, walked []string, rewrite func(string) string) string {
	t.Helper()
	ctx := context.Background()
	parameters := searchParameters{text: searchAtCutQuery, limit: searchDefaultLimit, viewer: reader}
	statement := parameters.kinds.statements().vectors.meaningEvery
	if rewrite != nil {
		statement = rewrite(statement)
	}
	reach := meaningVectorReach{walked: map[int][]string{searchDocumentKind: walked, searchCommentKind: walked}, noProject: true}
	arguments := append(presentMeaningArguments(t, ctx, database, parameters, queryVector(), w.embedder.Identity()), reach.arguments()...)
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(searchScanSettings(searchMeaningScan, searchStatementBound), forcedWalkSettings...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(ctx, "explain (analyze, costs off, timing off) "+statement, arguments...)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n")
}

// twinCopies is every live copy of the partitions of projects, by kind, id and vector, in order.
func twinCopies(t *testing.T, database *store.Store, projects []string) string {
	t.Helper()
	var copies string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(string_agg(kind || ':' || id || ':' || md5(embedding::text), ',' order by kind, id), '')
		from meaning_vectors where project_key = any($1)`, projects).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	return copies
}

// twinDifference names how the subject's and the twin's readings differ for the reader: the items,
// their order and the total of the answer, and the live copies of the walked partitions; "" where
// they are equal.
func twinDifference(subject, twin statementAnswer, subjectCopies, twinCopies string) string {
	var differences []string
	if !slices.Equal(subject.items, twin.items) {
		differences = append(differences, fmt.Sprintf("items %v against the twin's %v", subject.items, twin.items))
	}
	if subject.total != twin.total {
		differences = append(differences, fmt.Sprintf("total %d against the twin's %d", subject.total, twin.total))
	}
	if subjectCopies != twinCopies {
		differences = append(differences, fmt.Sprintf("walked copies %q against the twin's %q", subjectCopies, twinCopies))
	}
	return strings.Join(differences, "; ")
}

// hiddenComment writes a comment on the world's issue whose windows, windows of them, are each
// nearer the query than every readable window (cosine 0.99), embedded and copied into the
// project's partition through its graph, and answers its id. The first window is the one the
// embed queue writes; the rest are copies of it under their own ids, as a long comment's are.
func (w *vectorArmWorld) hiddenComment(t *testing.T, windows int) string {
	t.Helper()
	id := w.searchAtCutWorld.comment(t, "A remark about the halyards.")
	w.embedPost(t, "comment", id, angledVector(0.99, 5))
	processAllPending(t, w.database, w.embedder)
	if windows > 1 {
		seedExec(t, w.database, "give the hidden comment its windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
			select e.kind, e.id || '~' || g, e.text_snapshot, e.content_hash, e.embedded_hash, e.embedding, e.model, now(), e.covers, e.project_key
			  from embeddings e cross join generate_series(2, $2::int) g
			 where e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || $1`, id, windows)
	}
	var copies int
	if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors where project_key = $1 and owner_id = $2`,
		w.project, id).Scan(&copies); err != nil || copies != windows {
		t.Fatalf("the hidden comment has %d copies in %s (%v), want %d", copies, w.project, err, windows)
	}
	return id
}

// TestAHiddenRowChangesNoReadersMeaningResults holds R5 for the document and comment arms with
// the twin above: in each case the hidden rows are nearest the query, and the reader, who may read
// the world's project alone, reads the same items in the same order and the same total from the
// subject and from its twin, whose walked partitions hold the same live copies.
//   - "a comment deleted" and "a comment of 300 windows deleted": the subject soft-deletes the
//     comment through the route, the twin deletes its row; 300 dead copies near the query trap the
//     walk on both sides alike.
//   - "a comment added in a project the reader may not read": the subject writes it, embedded and
//     copied into that project's partition and graph; the twin never holds it.
//   - "a comment of no project the reader may not read": 1,001 windows, more than the arm reads
//     (searchWindowCandidates), of a comment on another session's conversation file; the twin never
//     holds it.
//
// Each has its control. The deletes' control puts one hidden copy back into the subject's
// partition, as a hide that missed it would leave it, and the comparison must name the walked
// copies. The no-project case's control tests the owner rule after the read's limit (the rule
// dropped from the read, and the reader's hidden items removed from the answer afterwards), and
// the readable comment the hidden windows then push out must make the answers differ.
func TestAHiddenRowChangesNoReadersMeaningResults(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		windows       int
	}{{"a comment deleted", "VTWA", 1}, {"a comment of 300 windows deleted", "VTWB", 300}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.project)
			graphs(t, w.database)
			w.prewarm(t, row.project)
			hidden := w.hiddenComment(t, row.windows)
			reader := model.Viewer{Sees: []string{row.project}}
			walked := []string{row.project}
			var kept struct{ project, kind, id, owner, author, model, embedding string }
			if err := w.database.Pool.QueryRow(context.Background(), `select project_key, kind, id, owner_id, author_kind, model, embedding::text
				from meaning_vectors where owner_id = $1 order by id limit 1`, hidden).Scan(&kept.project, &kept.kind, &kept.id, &kept.owner, &kept.author, &kept.model, &kept.embedding); err != nil {
				t.Fatal(err)
			}
			awaitBackgroundWrites(t, w.served)
			twin := storetest.Twin(t, w.database)
			asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+hidden, nil, "alice")
			seedExec(t, twin, "delete the comment's row in the twin", `delete from comments where id = $1::uuid`, hidden)
			subjectAnswer, twinAnswer := twinRead(t, w.database, w, reader, row.project, walked, false, nil), twinRead(t, twin, w, reader, row.project, walked, false, nil)
			if row.windows == 1 && !slices.Contains(subjectAnswer.items, "comment/"+w.comment) {
				t.Fatalf("the reader read %v, without the readable comment %s, so this compares nothing", subjectAnswer.items, w.comment)
			}
			if difference := twinDifference(subjectAnswer, twinAnswer, twinCopies(t, w.database, walked), twinCopies(t, twin, walked)); difference != "" {
				t.Errorf("after the hide the reader's reading differs from the twin's: %s", difference)
			}
			seedExec(t, w.database, "control: leave one hidden copy in the subject's graph", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
				values ($1, $2, $3, $4, $5, $6, $7::halfvec(1536))`, kept.project, kept.kind, kept.id, kept.owner, kept.author, kept.model, kept.embedding)
			difference := twinDifference(twinRead(t, w.database, w, reader, row.project, walked, false, nil), twinAnswer,
				twinCopies(t, w.database, walked), twinCopies(t, twin, walked))
			if !strings.Contains(difference, "walked copies") || !strings.Contains(difference, kept.id) {
				t.Errorf("control: with one hidden copy left in the graph the comparison answered %q, want it to name the copy %s", difference, kept.id)
			}
		})
	}
	t.Run("a comment added in a project the reader may not read", func(t *testing.T) {
		t.Parallel()
		w := newVectorArmWorld(t, "VTWC")
		graphs(t, w.database)
		w.prewarm(t, "VTWC")
		reader := model.Viewer{Sees: []string{"VTWC"}}
		walked := []string{"VTWC"}
		awaitBackgroundWrites(t, w.served)
		twin := storetest.Twin(t, w.database)
		other := createInteractionIssue(t, w.handler, "VTWD", "Another subject", "Its text.")
		added := decodeBody[model.Comment](t, asOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+other.Key+"/comments",
			map[string]any{"body": "A remark about the halyards."}, "alice")).ID
		embedWindowsAs(t, w.database, w.embedder, "comment_block", "comment/"+added, angledVector(0.99, 5))
		processAllPending(t, w.database, w.embedder)
		graphs(t, w.database)
		var copies int
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors where project_key = 'VTWD' and owner_id = $1`, added).Scan(&copies); err != nil || copies == 0 {
			t.Fatalf("the added comment has %d copies in VTWD (%v), so this reads nothing", copies, err)
		}
		subjectAnswer, twinAnswer := twinRead(t, w.database, w, reader, "", walked, false, nil), twinRead(t, twin, w, reader, "", walked, false, nil)
		if !slices.Contains(subjectAnswer.items, "comment/"+w.comment) {
			t.Fatalf("the reader read %v, without the readable comment %s, so this compares nothing", subjectAnswer.items, w.comment)
		}
		if difference := twinDifference(subjectAnswer, twinAnswer, twinCopies(t, w.database, walked), twinCopies(t, twin, walked)); difference != "" {
			t.Errorf("with the comment added in VTWD the reader's reading differs from the twin's: %s", difference)
		}
		// Control: the same reading as a reader of both projects, with both walked, reads the added
		// comment, which the twin does not hold.
		both := model.Viewer{Sees: []string{"VTWC", "VTWD"}}
		if difference := twinDifference(twinRead(t, w.database, w, both, "", []string{"VTWC", "VTWD"}, false, nil),
			twinRead(t, twin, w, both, "", []string{"VTWC", "VTWD"}, false, nil), "", ""); !strings.Contains(difference, "comment/"+added) {
			t.Errorf("control: a reader of both projects reads %q of difference, want the added comment %s named", difference, added)
		}
	})
	t.Run("a comment of no project the reader may not read", func(t *testing.T) {
		t.Parallel()
		w := newVectorArmWorld(t, "VTWE")
		graphs(t, w.database)
		w.prewarm(t, "VTWE")
		reader := model.Viewer{Sees: []string{"VTWE"}}
		walked := []string{"VTWE"}
		awaitBackgroundWrites(t, w.served)
		twin := storetest.Twin(t, w.database)
		hidden := seedConversationFileComment(t, w.database)
		windows := searchWindowCandidates + 1
		seedExec(t, w.database, "embed the conversation file's comment, nearer the query than every readable window",
			`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers)
			 select 'comment_block', 'comment/' || $1 || '#b1~' || g, 'Zebraquill wording here.', 'h', 'h', $2::vector, $3, now(), array['b1']
			   from generate_series(1, $4::int) g`, hidden, embed.Literal(angledVector(0.99, 5)), w.embedder.Identity(), windows)
		subjectAnswer, twinAnswer := twinRead(t, w.database, w, reader, "", walked, true, nil), twinRead(t, twin, w, reader, "", walked, true, nil)
		if !slices.Contains(subjectAnswer.items, "comment/"+w.comment) {
			t.Fatalf("the reader read %v, without the readable comment %s, so this compares nothing", subjectAnswer.items, w.comment)
		}
		if difference := twinDifference(subjectAnswer, twinAnswer, twinCopies(t, w.database, walked), twinCopies(t, twin, walked)); difference != "" {
			t.Errorf("with %d windows of a comment of no project the reader may not read, the reader's reading differs from the twin's: %s", windows, difference)
		}
		// Control: the reader's tests after the limit. The read of the comments of no project drops
		// every test of the reader's access - the owner rule, the comment's node and its blocks'
		// sight (meaningVectorCommentArm's no-project tests) - and the hidden comment is removed from
		// the answer afterwards, as tests applied past the read's limit remove it; its windows take
		// every place of the read first.
		tests := meaningVectorCommentArm.none.where(searchParam(searchMeaningSeenParam))
		drop := func(statement string) string {
			if count := strings.Count(statement, tests); count != 1 {
				t.Fatalf("control: the statement holds the no-project read's access tests %d times, want 1", count)
			}
			return strings.Replace(statement, tests, "c.deleted_at is null and c.issue_key is null and c.artifact_id is not null and a.project_key is null", 1)
		}
		// The read of the comments of no project is exact: it walks no graph of every project's
		// vectors (embeddings_cosine; the issue, ask and message arms walk their own kinds' graphs,
		// embeddings_cosine_<kind>). That graph is retired (store.RetiredIndexes), so no database a test
		// opens holds it: this one builds it again, as a rollback's rebuild does, so the check reads a
		// planner that could walk it. Its control orders the read by the bare distance, which the
		// planner serves with embeddings_cosine under the walk's settings, an approximate walk that
		// left out planted windows and made this control's outcome turn on the walk.
		rebuildRetiredIndexes(t, w.database)
		const shared = "using embeddings_cosine on embeddings"
		if plan := twinPlan(t, w.database, w, reader, walked, nil); strings.Contains(plan, shared) {
			t.Errorf("the no-project read walks embeddings_cosine, the graph of every project's vectors:\n%s", plan)
		}
		exactOrder := "order by (e.embedding <=> $9::vector) + 0\n   " + searchWindowLimit
		bare := func(statement string) string {
			if count := strings.Count(statement, exactOrder); count != 1 {
				t.Fatalf("control: the statement holds the no-project read's exact order %d times, want 1", count)
			}
			return strings.Replace(statement, exactOrder, "order by e.embedding <=> $9::vector\n   "+searchWindowLimit, 1)
		}
		if plan := twinPlan(t, w.database, w, reader, walked, bare); !strings.Contains(plan, shared) {
			t.Errorf("control: ordered by the bare distance the no-project read walks no embeddings_cosine, so the plan check reads nothing:\n%s", plan)
		}
		late := twinRead(t, w.database, w, reader, "", walked, true, drop)
		var reachable int
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from embeddings e
			join comments c on c.id = split_part(split_part(e.id, '#', 1), '/', 2)::uuid
			left join artifacts a on a.id = c.artifact_id
			where e.kind = 'comment_block' and e.project_key is null and e.embedding is not null and e.model = $1
			  and e.embedded_hash = e.content_hash and c.deleted_at is null and c.issue_key is null and c.artifact_id is not null and a.project_key is null`,
			w.embedder.Identity()).Scan(&reachable); err != nil {
			t.Fatal(err)
		}
		if reachable < windows {
			t.Fatalf("control: only %d windows of the comment of no project pass the read's own tests, want %d, so it cannot take the read's places", reachable, windows)
		}
		if !slices.Contains(late.items, "comment/"+hidden) {
			t.Errorf("control: with the reader's tests after the limit the read answered %v, without the hidden comment %s", late.items, hidden)
		}
		late.items = slices.DeleteFunc(late.items, func(item string) bool { return item == "comment/"+hidden })
		if slices.Contains(late.items, "comment/"+w.comment) {
			t.Errorf("control: with the reader's tests after the limit the reader still read the readable comment %s among %v; the hidden windows did not take the read's places", w.comment, late.items)
		}
	})
}

// TestStopMeaningVectorSyncHoldsTheCopiesFixed holds the seam a meaning arm's test stops the sync
// and the owner repair queue with (storetest.StopMeaningVectorSync): with it, a delete of the
// comment's window leaves its copy in the partition and queues no repair; the control, the same
// delete with the sync running, takes the copy out.
func TestStopMeaningVectorSyncHoldsTheCopiesFixed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		stop          bool
	}{{"stopped", "VSTP", true}, {"control: running", "VRUN", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.project)
			graphs(t, w.database)
			ctx := context.Background()
			copies := func() int {
				t.Helper()
				var n int
				if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and owner_id = $2`, row.project, w.comment).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := copies(); n == 0 {
				t.Fatal("the comment has no copy, so this reads nothing")
			}
			if row.stop {
				storetest.StopMeaningVectorSync(t, w.database)
			}
			seedExec(t, w.database, "delete the comment's windows", `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, w.comment)
			if n := copies(); row.stop != (n > 0) {
				t.Errorf("with the sync stopped %t the comment keeps %d copies", row.stop, n)
			}
		})
	}
}
