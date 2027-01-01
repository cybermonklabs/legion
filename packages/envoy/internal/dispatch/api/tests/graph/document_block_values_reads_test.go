//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const statedDocumentBlocks = `
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	select b.kind, b.id, v.kind, 'value', v.value, made.at, made.who, made.source_event
	from graph_nodes b
	join lateral (
		select at, who, source_event from graph_tuples
		where from_kind = b.kind and from_id = b.id and kind = 'state' and to_kind = 'value'
		order by at, source_event, seq limit 1
	) made on true
	join graph_nodes d on d.kind = 'artifact' and d.id = split_part(b.id, '#', 1)
	cross join lateral (values ('visibility', b.visibility), ('project', b.project_key)) v(kind, value)
	where b.kind = 'block' and v.value <> ''
	  and not exists (select from graph_tuples t where t.from_kind = b.kind and t.from_id = b.id and t.kind = v.kind)`

const privateBlocksProject = "ASPV"

type blockRead struct {
	route, when, target string
	private             bool
}

type writtenBlocks struct {
	rig   *testserver.AsOfRig
	spec  string
	reads []blockRead
}

func writeBlocksToRead(t *testing.T) writtenBlocks {
	began := time.Now()
	defer func() { t.Logf("TIMED the corpus in %s", time.Since(began)) }()
	t.Helper()
	rig := testserver.NewAsOfRig(t)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	world.SeedHiddenComment(t, rig.Handler, rig.Database)
	world.SeedAnsweredThenResolved(t, rig.Handler, rig.Database)

	const requirement = "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n"
	const kept, dropped = "# Blocks\n\nA paragraph that stays.\n", "\n:::requirement{#r2}\nA block that goes and comes back.\n:::\n"
	type written struct{ issue, spec, blocks, target string }
	write := func(project string) written {
		t.Helper()
		issue := apitest.AsOfIssue(t, rig.Handler, map[string]any{"project": project, "title": "A document others point into", "spec": requirement})
		w := written{issue: issue.Key, spec: issue.PrimaryArtifactID, target: refs.BlockRef("dispatch://"+issue.Key+"/spec", "r1")}
		for _, content := range []string{kept + dropped, kept, kept + dropped} {
			w.blocks = apitest.AsOfUpload(t, rig.Handler, "/api/v1/issues/"+issue.Key, "blocks.md", content).ID
		}
		apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "See " + w.target + "."}, "alice")
		apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses", map[string]any{
			"on": w.target, "kind": "trade-off", "findings": []string{"A finding for each reader."},
		}, "alice")
		apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses", map[string]any{
			"on": w.target, "kind": "botec", "findings": []string{"A finding its author keeps."}, "visibility": graphstore.VisibilityAuthor,
		}, apitest.BrokerTestPerson)
		return w
	}
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": privateBlocksProject, "name": "A private project"}, "alice")
	public, private := write(apitest.AsOfProject), write(privateBlocksProject)
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+world.Parent+"/comments",
		map[string]any{"body": "It rests on " + public.target + " and " + private.target + "."}, "alice")

	var reads []blockRead
	add := func(route string, targets ...string) {
		for _, target := range targets {
			reads = append(reads, blockRead{route: route, when: "now", target: target})
		}
	}
	for _, row := range testserver.AsOfEqualityRows {
		for _, read := range row.Reads(world) {
			add(row.Route, read.Target)
		}
	}
	documents := []string{"dispatch://" + world.Parent + "/spec", "dispatch://" + world.Parent}
	for _, w := range []written{public, private} {
		documents = append(documents, "dispatch://"+w.issue+"/spec", w.target, refs.BlockRef("dispatch://"+w.issue+"/artifact/blocks-md", "r2"))
		add("GET /api/v1/issues/{key}/artifacts/{slug}/blocks", "/api/v1/issues/"+w.issue+"/artifacts/spec/blocks", "/api/v1/issues/"+w.issue+"/artifacts/blocks-md/blocks")
		add("GET /api/v1/artifacts/{id}/text", "/api/v1/artifacts/"+w.spec+"/text?blocks=true", "/api/v1/artifacts/"+w.blocks+"/text?blocks=true")
		add("GET /api/v1/artifacts/{id}/versions/{number}", "/api/v1/artifacts/"+w.blocks+"/versions/2")
	}
	for _, version := range []string{"v1", "v2"} {
		for _, direction := range []string{"to", "from"} {
			for _, address := range documents {
				add("GET /api/"+version+"/references", "/api/"+version+"/references?"+url.Values{direction: {address}}.Encode())
			}
		}
		for _, w := range []written{public, private} {
			for _, document := range []string{"/spec", "/artifact/blocks-md"} {
				add("GET /api/"+version+"/references", "/api/"+version+"/references?"+url.Values{"to": {"dispatch://" + w.issue + document}, "kind": {"part_of"}}.Encode())
			}
		}
	}

	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+public.spec+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A block of a later version.\n"}},
		"summary": "One more block",
	}, "alice")
	makePrivate(t, rig, privateBlocksProject)
	rig.Settle(t)
	apitest.FillTextVersionsPast(t, rig.Database, cut)

	for _, read := range slices.Clone(reads) {
		if !strings.HasSuffix(read.route, "/references") {
			reads = append(reads, blockRead{route: read.route, when: "in the past", target: testserver.WithAsOf(t, read.target, cut)})
		}
	}
	for index := range reads {
		reads[index].private = slices.ContainsFunc([]string{private.issue, private.spec, private.blocks}, func(name string) bool {
			return strings.Contains(reads[index].target, name)
		})
	}
	return writtenBlocks{rig: rig, spec: public.spec, reads: reads}
}

const readsAtOnceOfACaller = 4

func (w writtenBlocks) answers(t *testing.T, rigs ...*testserver.AsOfRig) []map[string]string {
	t.Helper()
	began, over, most := time.Now(), make(chan struct{}), make(chan int)
	go func() {
		peak := 0
		defer func() { most <- peak }()
		watch, err := pgx.Connect(context.Background(), rigs[0].Database.Pool.Config().ConnString())
		if err != nil {
			t.Errorf("connect the count of connections: %v", err)
			return
		}
		defer watch.Close(context.Background())
		for {
			held := 0
			if err := watch.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and state <> 'idle'`).Scan(&held); err != nil {
				t.Errorf("count the connections: %v", err)
				return
			}
			peak = max(peak, held)
			select {
			case <-over:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	defer func() {
		close(over)
		t.Logf("TIMED %d reads on %d databases in %s, at most %d connections at work at once in one database", len(w.reads), len(rigs), time.Since(began), <-most)
	}()
	var reading sync.WaitGroup
	var held sync.Mutex
	answers := make([]map[string]string, len(rigs))
	for database, rig := range rigs {
		answers[database] = map[string]string{}
		for _, caller := range readersOfBlocks(t, rig) {
			for first := range readsAtOnceOfACaller {
				reading.Go(func() {
					for index := first; index < len(w.reads); index += readsAtOnceOfACaller {
						one := w.reads[index]
						answer := rig.Read(t, caller, one.target, false)
						if answer.Status == http.StatusBadRequest {
							t.Errorf("GET %s is refused and compares nothing: %s", one.target, answer.Body)
						}
						if one.private && (answer.Status == http.StatusOK) != (caller.Login != "") {
							t.Errorf("GET %s, %s, answers %d, want 200 for the owner and the member of the private project alone: %s", one.target, one.when, answer.Status, answer.Body)
						}
						held.Lock()
						answers[database][fmt.Sprintf("GET %s as %s, %s", one.target, caller.Name, one.when)] = answerWithoutItsReadTime(answer)
						held.Unlock()
					}
				})
			}
		}
	}
	reading.Wait()
	return answers
}

func requireTheSameAnswers(t *testing.T, what string, want, got map[string]string) {
	t.Helper()
	served := 0
	for read, answer := range want {
		if strings.HasPrefix(answer, "200 ") {
			served++
		}
		if got[read] != answer {
			t.Errorf("a read answers otherwise %s: %s\n    first  %s\n    second %s", what, read, answer, got[read])
		}
	}
	t.Logf("%d reads compared, %d of them answered 200", len(want), served)
}

func requireTheCensusAgrees(t *testing.T, what string, database *store.Store) {
	began := time.Now()
	defer func() { t.Logf("TIMED the census in %s", time.Since(began)) }()
	t.Helper()
	report, err := graphcensus.StoreCensus(t.Context(), database.Pool.Config().ConnString(), false, docs.ReturnDeclined)
	if err != nil {
		t.Fatalf("take the census of %s: %v", what, err)
	}
	for _, kind := range report.Kinds {
		if kind.Kind == "block_visibility_project" && kind.Rows == 0 {
			t.Errorf("the census of %s read no block of a document", what)
		}
		if kind.NodeKind == refs.BlockNodeKind && kind.RowDifferences+kind.NodeDifferences != 0 {
			t.Errorf("the census of %s, kind %s, names %+v and %+v, want no difference", what, kind.Kind, kind.ReportedRows, kind.ReportedNodes)
		}
	}
}

func TestEveryReadAnswersTheSameWithAndWithoutABlocksOwnValues(t *testing.T) {
	t.Parallel()
	written := writeBlocksToRead(t)
	database := written.rig.Database
	without := written.answers(t, written.rig)[0]
	stated, err := database.Pool.Exec(t.Context(), statedDocumentBlocks)
	if err != nil {
		t.Fatalf("state the visibility and the project of each block of a document: %v", err)
	}
	if stated.RowsAffected() == 0 {
		t.Fatal("each block of a document already states its visibility and its project, so the reads were compared with themselves")
	}
	with := written.answers(t, written.rig)[0]
	requireTheSameAnswers(t, "with a block's own values", without, with)

	var block string
	if err := database.Pool.QueryRow(t.Context(),
		`select ref_key || '#r1' from artifacts where id = $1::uuid`, written.spec).Scan(&block); err != nil {
		t.Fatalf("read the requirement's node: %v", err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update graph_nodes set visibility = 'author', made_by = $3 where kind = $1 and id = $2`,
			refs.BlockNodeKind, block, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	}); err != nil {
		t.Fatalf("reserve the requirement for its author: %v", err)
	}
	written.reads = slices.DeleteFunc(written.reads, func(read blockRead) bool { return read.route != "GET /api/v1/references" })
	reserved := written.answers(t, written.rig)[0]
	if !slices.ContainsFunc(slices.Collect(maps.Keys(reserved)), func(read string) bool { return reserved[read] != with[read] }) {
		t.Error("no read answers otherwise once a block is its author's alone, so the comparison sees no block's visibility")
	}
}

// Every read answers the same, now and in the past, to the owner, a member and one outside the private project, once
// the rows of a document's blocks lack what another row holds, and a read of blocks does while only some of them do.
// The block r1 joined its document after the time of its version, as one that a tick indexes does, and r2 came back.
func TestEveryReadAnswersTheSameWhileTheRowsOfABlockGetShorter(t *testing.T) {
	// Not parallel: its reads at once hold more connections than one slot of the test connection budget.
	written := writeBlocksToRead(t)
	database := written.rig.Database
	apitest.SeedExec(t, database, "a later join of each block r1", `
		with late as (
			update document_blocks set created_at = created_at + interval '1 millisecond' where block_id = 'r1' returning node_address
		)
		update graph_tuples joined set at = joined.at + interval '1 millisecond' from late
		where joined.from_kind = 'block' and joined.from_id = late.node_address and joined.kind = 'in_document'`)
	whole := written.answers(t, written.rig)[0]

	var firsts []string
	if err := database.Pool.QueryRow(t.Context(), `
		select array_agg(first.id) from (
			select min(id) as id from graph_nodes where kind = 'block' group by split_part(id, '#', 1)
		) first`).Scan(&firsts); err != nil {
		t.Fatalf("read the first block of each document: %v", err)
	}
	storetest.LeaveWritersToEvents(t, database)
	storetest.ReturnEverySecondWriter(t, database)
	storetest.LeaveFirstRowsToPlacements(t, database, firsts...)
	ofBlocks := written
	ofBlocks.reads = slices.DeleteFunc(slices.Clone(written.reads), func(read blockRead) bool {
		return !strings.HasSuffix(read.route, "/references") && !strings.Contains(read.route, "/artifacts/")
	})
	requireTheSameAnswers(t, "once one document no longer holds whole and shorter rows", ofBlocks.answers(t, written.rig)[0], whole)
	storetest.LeaveWritersToEvents(t, database)
	storetest.LeaveFirstRowsToPlacements(t, database)
	var late, returned, others int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where block = 'r1' and joins = 1), count(*) filter (where block = 'r2' and joins = 1),
		       count(*) filter (where block in ('r1', 'r2') and joins <> 1)
		from (
			select split_part(b.id, '#', 2) as block, count(joined.seq) as joins
			from graph_nodes b
			left join graph_tuples joined on joined.from_kind = b.kind and joined.from_id = b.id and joined.kind = 'in_document'
			where b.kind = 'block' group by b.id
		) held`).Scan(&late, &returned, &others); err != nil || late < 2 || returned < 2 || others != 0 {
		t.Fatalf("%d blocks r1 and %d blocks r2 keep one join and %d keep another number (%v), want both of each to keep the join that no part_of states", late, returned, others, err)
	}
	requireTheSameAnswers(t, "with each row in its shorter form", whole, written.answers(t, written.rig)[0])
	requireTheCensusAgrees(t, "the database of the shorter rows", database)
}

func TestEveryReadAnswersTheSameAfterTheRunThatDeletesABlocksOwnValues(t *testing.T) {
	// Not parallel: its reads at once hold more connections than one slot of the test connection budget.
	written := writeBlocksToRead(t)
	database := written.rig.Database
	stated, err := database.Pool.Exec(t.Context(), statedDocumentBlocks)
	if err != nil {
		t.Fatalf("state the visibility and the project of each block of a document: %v", err)
	}
	with := written.answers(t, written.rig)[0]

	conn, err := store.Connect(t.Context(), database.Pool.Config().ConnString(), "envoy-dispatch graph-copies")
	if err != nil {
		t.Fatalf("connect the run that deletes a block's own values: %v", err)
	}
	defer conn.Close(context.Background())
	if _, err := database.Pool.Exec(t.Context(), `update key_fill_control set paused = true`); err != nil {
		t.Fatalf("pause the key fill: %v", err)
	}
	report, err := graphcensus.NewCopiesRun(conn, clock.Real(), nil).Delete(t.Context())
	if err != nil {
		t.Fatalf("delete each block's own values: %v", err)
	}
	if deleted := report.Goes[graphstore.AttributeProject] + report.Goes[graphstore.AttributeVisibility]; deleted == 0 || deleted != stated.RowsAffected() {
		t.Errorf("the run deleted %d rows and kept %v, want each of the %d stated rows deleted", deleted, report.Stays, stated.RowsAffected())
	}
	for reason, kept := range report.Stays {
		if reason != "no_document" {
			t.Errorf("the run kept %v of %s for %q, want it to keep only the values of a block that is in no document", kept.Rows, kept.Example, reason)
		}
	}
	requireTheSameAnswers(t, "after the run that deletes a block's own values", with, written.answers(t, written.rig)[0])
	requireTheCensusAgrees(t, "the database whose copies are deleted", database)
}

func TestEveryReadOfBlocksWithoutTheirOwnValuesAnswersTheSameOnARestoredCopy(t *testing.T) {
	t.Parallel()
	written := writeBlocksToRead(t)
	requireTheCensusAgrees(t, "the database that the server wrote", written.rig.Database)
	restored := testserver.NewAsOfRigOn(t, storetest.Restore(t, written.rig.Database), testserver.TestServerOptions{})
	answers := written.answers(t, written.rig, restored)
	requireTheSameAnswers(t, "on a restored copy", answers[0], answers[1])
	requireTheCensusAgrees(t, "a restored copy", restored.Database)
}

func readersOfBlocks(t *testing.T, rig *testserver.AsOfRig) []apitest.AsOfReader {
	t.Helper()
	callers := rig.Callers(t)
	outsider := slices.IndexFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Name == "a token without person" })
	if outsider < 0 {
		t.Fatal("the rig has no token without person, so no reader stands outside the private project")
	}
	return []apitest.AsOfReader{
		rig.CallerNaming(t, apitest.BrokerTestPerson, apitest.BrokerTestSession, privateBlocksProject),
		rig.CallerNaming(t, apitest.AsOfOtherPerson, apitest.AsOfOtherSession, privateBlocksProject),
		callers[outsider],
	}
}

func makePrivate(t *testing.T, rig *testserver.AsOfRig, project string) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, project, apitest.BrokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, project, model.ProjectPrivate, by)
		return err
	}); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	apitest.SeedExec(t, rig.Database, "list a member beside the owner of the private project",
		`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, $2, $3, $4)`,
		project, access.PrincipalPerson, apitest.AsOfOtherPerson, by)
}

func answerWithoutItsReadTime(answer apitest.AsOfAnswer) string {
	var body any
	if err := json.Unmarshal(answer.Body, &body); err != nil {
		return fmt.Sprintf("%d %s", answer.Status, answer.Body)
	}
	for _, member := range []string{"took_ms", "search_id", "as_of", "asks.*.age_seconds", "*.claim_liveness.takeable_at"} {
		apitest.DropMember(body, strings.Split(member, "."))
	}
	held, _ := json.Marshal(body)
	return fmt.Sprintf("%d %s", answer.Status, held)
}
