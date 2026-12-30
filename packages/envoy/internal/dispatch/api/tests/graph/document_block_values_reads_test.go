//go:build testhooks

package graph_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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
	select b.kind, b.id, v.kind, 'value', v.value, b.made_at, b.made_by, 0
	from graph_nodes b
	join graph_nodes d on d.kind = 'artifact' and d.id = split_part(b.id, '#', 1)
	cross join lateral (values ('visibility', b.visibility), ('project', b.project_key)) v(kind, value)
	where b.kind = 'block' and v.value <> ''
	  and not exists (select from graph_tuples t where t.from_kind = b.kind and t.from_id = b.id and t.kind = v.kind)`

func TestEveryReadAnswersTheSameWithAndWithoutABlocksOwnValues(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	world.SeedHiddenComment(t, rig.Handler, rig.Database)
	world.SeedAnsweredThenResolved(t, rig.Handler, rig.Database)
	const privateProject = "ASPV"
	callers := readersOfBlocks(t, rig, privateProject)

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
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": privateProject, "name": "A private project"}, "alice")
	public, private := write(apitest.AsOfProject), write(privateProject)
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+world.Parent+"/comments",
		map[string]any{"body": "It rests on " + public.target + " and " + private.target + "."}, "alice")

	var routes []string
	targets := map[string][]string{}
	add := func(route string, reads ...string) {
		if _, held := targets[route]; !held {
			routes = append(routes, route)
		}
		targets[route] = append(targets[route], reads...)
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
	}

	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	world.WriteAfterTheCut(t, rig.Handler)
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+public.spec+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A block of a later version.\n"}},
		"summary": "One more block",
	}, "alice")
	makePrivate(t, rig, privateProject)
	rig.Settle(t)
	apitest.FillTextVersionsPast(t, rig.Database, cut)

	readAll := func(what string, rig *testserver.AsOfRig, callers []apitest.AsOfReader, routes ...string) map[string]string {
		t.Helper()
		read := make([]map[string]string, len(callers))
		t.Run(what, func(t *testing.T) {
			for index, caller := range callers {
				read[index] = map[string]string{}
				t.Run(caller.Name, func(t *testing.T) {
					t.Parallel()
					ask := func(when, target string) {
						answer := rig.Read(t, caller, target, false)
						if answer.Status == http.StatusBadRequest {
							t.Fatalf("GET %s is refused and compares nothing: %s", target, answer.Body)
						}
						read[index][fmt.Sprintf("GET %s as %s, %s", target, caller.Name, when)] = answerWithoutItsReadTime(answer)
					}
					for _, route := range routes {
						for _, target := range targets[route] {
							ask("now", target)
							if !strings.HasSuffix(route, "/references") {
								ask("in the past", testserver.WithAsOf(t, target, cut))
							}
						}
					}
				})
			}
		})
		answers := map[string]string{}
		for _, one := range read {
			maps.Copy(answers, one)
		}
		return answers
	}
	served := func(answers map[string]string) int {
		count := 0
		for _, answer := range answers {
			if strings.HasPrefix(answer, "200 ") {
				count++
			}
		}
		return count
	}
	differences := func(want, got map[string]string) []string {
		var differing []string
		for read, answer := range want {
			if got[read] != answer {
				differing = append(differing, fmt.Sprintf("%s\n    first  %s\n    second %s", read, answer, got[read]))
			}
		}
		return differing
	}
	requireTheCensusAgrees := func(what string, database *store.Store) {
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

	without := readAll("without a block's own values", rig, callers, routes...)
	for _, caller := range callers {
		read := fmt.Sprintf("GET /api/v1/artifacts/%s/text?blocks=true as %s, now", private.spec, caller.Name)
		if answer, member := without[read], caller.Login != ""; strings.HasPrefix(answer, "200 ") != member {
			t.Errorf("%s answers %q, want 200 for the owner and the member of the private project alone", read, answer)
		}
	}
	requireTheCensusAgrees("the database that the server wrote", rig.Database)
	restored := testserver.NewAsOfRigOn(t, storetest.Restore(t, rig.Database), testserver.TestServerOptions{})
	for _, differing := range differences(without, readAll("on a restored copy", restored, readersOfBlocks(t, restored, privateProject), routes...)) {
		t.Errorf("a read answers otherwise on a restored copy: %s", differing)
	}
	requireTheCensusAgrees("a restored copy", restored.Database)

	stated, err := rig.Database.Pool.Exec(t.Context(), statedDocumentBlocks)
	if err != nil {
		t.Fatalf("state the visibility and the project of each block of a document: %v", err)
	}
	if stated.RowsAffected() == 0 {
		t.Fatal("each block of a document already states its visibility and its project, so the reads were compared with themselves")
	}
	with := readAll("with a block's own values", rig, callers, routes...)
	t.Logf("%d reads of %d routes, %d of them answered 200, before and after %d rows were stated", len(without), len(routes), served(without), stated.RowsAffected())
	for _, differing := range differences(without, with) {
		t.Errorf("a read answers otherwise with a block's own values: %s", differing)
	}

	var block string
	if err := rig.Database.Pool.QueryRow(t.Context(),
		`select ref_key || '#r1' from artifacts where id = $1::uuid`, public.spec).Scan(&block); err != nil {
		t.Fatalf("read the requirement's node: %v", err)
	}
	if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update graph_nodes set visibility = 'author', made_by = $3 where kind = $1 and id = $2`,
			refs.BlockNodeKind, block, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	}); err != nil {
		t.Fatalf("reserve the requirement for its author: %v", err)
	}
	reserved := readAll("with a reserved block", rig, callers, "GET /api/v1/references")
	if !slices.ContainsFunc(slices.Collect(maps.Keys(reserved)), func(read string) bool { return reserved[read] != with[read] }) {
		t.Error("no read answers otherwise once a block is its author's alone, so the comparison sees no block's visibility")
	}
}

func readersOfBlocks(t *testing.T, rig *testserver.AsOfRig, private string) []apitest.AsOfReader {
	t.Helper()
	callers := rig.Callers(t)
	outsider := slices.IndexFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Name == "a token without person" })
	if outsider < 0 {
		t.Fatal("the rig has no token without person, so no reader stands outside the private project")
	}
	return []apitest.AsOfReader{
		rig.CallerNaming(t, apitest.BrokerTestPerson, apitest.BrokerTestSession, private),
		rig.CallerNaming(t, apitest.AsOfOtherPerson, apitest.AsOfOtherSession, private),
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
