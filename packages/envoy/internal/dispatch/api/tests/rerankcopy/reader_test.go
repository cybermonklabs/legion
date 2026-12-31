//go:build testhooks

package rerankcopy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	readerWord    = "zqxreader"
	readerEmail   = "reader-novlx@example.invalid"
	readerControl = "alice"
	readerSession = "session-zqxreader-own-0001"
)

var readerLeftOut = []string{"VLX", "VLXB"}

type readerItems struct {
	public, forbidden map[string]string
}

func (s readerItems) add(forbidden bool, why, kind, id string) {
	if forbidden {
		s.forbidden[kind+"/"+id] = why
	} else {
		s.public[kind+"/"+id] = why
	}
}

type readerReranker struct {
	mu     sync.Mutex
	inputs []rerank.Input
}

func (r *readerReranker) Identity() string { return "reader-stand-in" }

func (r *readerReranker) Rerank(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	order := make([]int, len(inputs))
	for i := range inputs {
		order[i] = len(inputs) - 1 - i
	}
	r.inputs = append(r.inputs, inputs...)
	return order, nil
}

func (r *readerReranker) take() []rerank.Input {
	r.mu.Lock()
	defer r.mu.Unlock()
	inputs := r.inputs
	r.inputs = nil
	return inputs
}

func readerSQLDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("RERANK_COPY_READER_SQL")
	if dir == "" {
		t.Fatal("RERANK_COPY_READER_SQL must name the directory of add_reader.sql, remove_reader.sql and forbidden_items.sql")
	}
	for _, name := range []string{"add_reader.sql", "remove_reader.sql", "forbidden_items.sql"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("RERANK_COPY_READER_SQL names %s, which holds no %s: %v", dir, name, err)
		}
	}
	return dir
}

func readerPsqlRun(t *testing.T, database *store.Store, file string, variables ...string) (string, error) {
	t.Helper()
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Fatalf("psql is not on PATH: %v", err)
	}
	config := database.Pool.Config().ConnConfig
	args := []string{"-X", "-q", "-v", "ON_ERROR_STOP=1"}
	for _, variable := range variables {
		args = append(args, "-v", variable)
	}
	command := exec.CommandContext(t.Context(), psql, append(args, "-f", file)...)
	command.Env = append(os.Environ(), "PGHOST="+config.Host, "PGPORT="+strconv.Itoa(int(config.Port)), "PGUSER="+config.User,
		"PGDATABASE="+config.Database, "PGPASSWORD="+config.Password, "PGAPPNAME=rerankcopy-reader")
	out, err := command.CombinedOutput()
	return string(out), err
}

func readerPsql(t *testing.T, database *store.Store, file string, variables ...string) string {
	t.Helper()
	out, err := readerPsqlRun(t, database, file, variables...)
	if err != nil {
		t.Fatalf("psql -f %s %v: %v\n%s", filepath.Base(file), variables, err, out)
	}
	return out
}

func readerPsqlRefused(t *testing.T, database *store.Store, file string, variables ...string) string {
	t.Helper()
	out, err := readerPsqlRun(t, database, file, variables...)
	if err == nil {
		t.Fatalf("psql -f %s %v succeeded, want a refusal\n%s", filepath.Base(file), variables, out)
	}
	return out
}

func readerTableCounts(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select format('%I.%I', schemaname, tablename) from pg_tables
		where schemaname not in ('pg_catalog', 'information_schema') order by 1`)
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("read a table name: %v", err)
		}
		names = append(names, name)
	}
	rows.Close()
	if rows.Err() != nil || len(names) == 0 {
		t.Fatalf("list the tables: %v, %d names", rows.Err(), len(names))
	}
	counts := map[string]int64{}
	for _, name := range names {
		var n int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+name).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		counts[name] = n
	}
	return counts
}

func readerCountDiff(before, after map[string]int64) map[string]int64 {
	diff := map[string]int64{}
	for name := range maps.Keys(before) {
		if after[name] != before[name] {
			diff[name] = after[name] - before[name]
		}
	}
	for name := range maps.Keys(after) {
		if _, held := before[name]; !held {
			diff[name] = after[name]
		}
	}
	return diff
}

func readerForbidden(t *testing.T, database *store.Store, file string) map[string]bool {
	t.Helper()
	statement, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	rows, err := database.Pool.Query(t.Context(), string(statement), readerLeftOut)
	if err != nil {
		t.Fatalf("run forbidden_items.sql: %v", err)
	}
	defer rows.Close()
	set := map[string]bool{}
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			t.Fatalf("read a forbidden item: %v", err)
		}
		set[kind+"/"+id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the forbidden items: %v", err)
	}
	return set
}

func readerSeedRow(t *testing.T, database *store.Store, what, query string, args ...any) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&id); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
	return id
}

func readerSeed(t *testing.T, handler http.Handler, database *store.Store) readerItems {
	t.Helper()
	items := readerItems{public: map[string]string{}, forbidden: map[string]string{}}
	alice := `{"kind":"user","id":"alice"}`
	for _, project := range []string{"RDRA", "RDRB", "VLX"} {
		apitest.SeedExec(t, database, "project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	issues := map[string]string{}
	for n, project := range []string{"RDRA", "RDRB", "VLX"} {
		left := project == "VLX"
		why := "an item of the public project " + project
		if left {
			why = "an item of the left-out project VLX"
		}
		key := apitest.CreateSearchIssue(t, handler, project, readerWord+" issue of "+project, "The "+readerWord+" spec of "+project+".")
		issues[project] = key
		items.add(left, why, "issue", key)
		items.add(left, why+": the spec of "+key, "document", readerSeedRow(t, database, "the spec of "+key,
			`select id::text from artifacts where issue_key = $1 and kind = 'doc'`, key))
		document := apitest.UploadDocument(t, handler, "/api/v1/projects/"+project, "zqxreader-notes.md",
			"# Notes\n\nThe "+readerWord+" notes of "+project+".\n").Artifact.ID
		items.add(left, why, "document", document)
		items.add(left, why, "comment", readerSeedRow(t, database, "a comment on "+key,
			`insert into comments (issue_key, author, body) values ($1, $2::jsonb, $3) returning id::text`, key, alice, "A "+readerWord+" comment on "+key+"."))
		items.add(left, why, "comment", readerSeedRow(t, database, "a comment on the document of "+project,
			`insert into comments (artifact_id, author, body) values ($1::uuid, $2::jsonb, $3) returning id::text`, document, alice, "A "+readerWord+" comment on the notes of "+project+"."))
		items.add(left, why, "message", apitest.CreateIssueMessage(t, handler, key, map[string]any{"body": "A " + readerWord + " message on " + key + "."}, "alice").ID)
		ask := fmt.Sprintf("00000000-0000-4000-8000-%012d", 9100+n)
		apitest.SeedAsk(t, database, key, ask, "Is the "+readerWord+" question of "+project+" answered?")
		items.add(left, why, "ask", ask)
	}

	thread := apitest.CreateIssueMessage(t, handler, issues["RDRA"], map[string]any{"body": "The " + readerWord + " hidden conversation starts here."}, "alice").ID
	reply := apitest.CreateIssueMessage(t, handler, issues["RDRA"], map[string]any{"body": "The " + readerWord + " hidden conversation goes on.", "in_reply_to": thread}, "alice").ID
	for _, id := range []string{thread, reply} {
		var nodes int64
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_nodes where kind = 'message' and id = $1`, id).Scan(&nodes); err != nil {
			t.Fatalf("read the node of message %s: %v", id, err)
		}
		if nodes == 0 {
			apitest.SeedExec(t, database, "the node of message "+id, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				values ('message', $1, 'message', 'author', 'live', now(), $2::jsonb, coalesce((select max(id) from events), 0), 'RDRA')`, id, alice)
		} else {
			apitest.SeedExec(t, database, "hide the node of message "+id, `update graph_nodes set visibility = 'author' where kind = 'message' and id = $1`, id)
		}
		items.add(true, "a message of a hidden conversation in the public project RDRA", "message", id)
	}
	deletedComment := readerSeedRow(t, database, "a deleted comment",
		`insert into comments (issue_key, author, body) values ($1, $2::jsonb, $3) returning id::text`, issues["RDRA"], alice, "A deleted "+readerWord+" comment.")
	apitest.SeedExec(t, database, "delete a comment", `update comments set deleted_at = now(), deleted_by = $2::jsonb where id = $1::uuid`, deletedComment, alice)
	items.add(true, "a deleted comment in RDRA", "comment", deletedComment)
	deletedMessage := apitest.CreateIssueMessage(t, handler, issues["RDRA"], map[string]any{"body": "A deleted " + readerWord + " message."}, "alice").ID
	apitest.SeedExec(t, database, "delete a message", `update messages set deleted_at = now(), deleted_by = $2::jsonb where id = $1::uuid`, deletedMessage, alice)
	items.add(true, "a deleted message in RDRA", "message", deletedMessage)

	direct := apitest.SeedConversationMessage(t, database, model.Actor{Kind: "user", ID: "alice"}, "A "+readerWord+" direct message to an agent.", "session:"+readerSession)
	items.add(true, "a direct message, of no project", "message", direct)
	file := readerSeedRow(t, database, "a file of an agent's own conversation",
		`insert into artifacts (session_id, slug, name, kind, created_by) values ($1, 'zqxreader-own-md', 'zqxreader-own.md', 'file',
			jsonb_build_object('kind', 'session', 'id', $1::text)) returning id::text`, readerSession)
	items.add(true, "a file of an agent's own conversation, of no project", "document", file)
	items.add(true, "a comment on a file of an agent's own conversation", "comment", readerSeedRow(t, database, "a comment on the agent's file",
		`insert into comments (artifact_id, author, body) values ($1::uuid, $2::jsonb, $3) returning id::text`, file, alice, "A "+readerWord+" comment on the agent's own file."))
	items.add(true, "an ask on a file of an agent's own conversation", "ask", readerSeedRow(t, database, "an ask on the agent's file",
		`insert into asks (artifact_id, author, question) values ($1::uuid, $2::jsonb, $3) returning id::text`, file, alice, "Is the "+readerWord+" file of the agent read?"))
	return items
}

type readerHit struct{ Kind, ID string }

func readerSearch(t *testing.T, handler http.Handler, person, arm string) []readerHit {
	t.Helper()
	query := url.Values{"q": {readerWord}, "limit": {"50"}}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search?"+query.Encode(), nil)
	request.Header.Set("X-Dispatch-User", person)
	for name, value := range armHeaders(arm) {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(t.Context()))
	if response.Code != http.StatusOK {
		t.Fatalf("search as %s, arm %s: status %d: %s", person, arm, response.Code, response.Body.String())
	}
	var page struct {
		Results []readerHit `json:"results"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("search as %s, arm %s: %v", person, arm, err)
	}
	return page.Results
}

func readerRequireSet(t *testing.T, what string, got map[string]bool, items readerItems) {
	t.Helper()
	for item, why := range items.forbidden {
		if !got[item] {
			t.Errorf("%s: %s (%s) is not in the set", what, item, why)
		}
	}
	for item, why := range items.public {
		if got[item] {
			t.Errorf("%s: %s (%s) is in the set", what, item, why)
		}
	}
}

func readerForbiddenHits(t *testing.T, handler http.Handler, forbidden map[string]bool) int {
	t.Helper()
	n := 0
	for _, hit := range readerSearch(t, handler, readerEmail, armPlain) {
		if forbidden[hit.Kind+"/"+hit.ID] {
			n++
		}
	}
	return n
}

func readerRerankLeftOut(inputs []rerank.Input) (leftOut int, unnamed []string) {
	for _, in := range inputs {
		switch project := projectOf(in.OwnerKey); {
		case project == "":
			unnamed = append(unnamed, in.Kind)
		case slices.Contains(readerLeftOut, project):
			leftOut++
		}
	}
	slices.Sort(unnamed)
	return leftOut, unnamed
}

func readerSearchAll(t *testing.T, handler http.Handler, reranker *readerReranker, forbidden map[string]bool, items readerItems, state string) {
	t.Helper()
	controlTotal := 0
	for _, arm := range allArms {
		reranker.take()
		hits := readerSearch(t, handler, readerEmail, arm)
		found, bad := map[string]bool{}, []string{}
		for _, hit := range hits {
			item := hit.Kind + "/" + hit.ID
			found[item] = true
			if forbidden[item] {
				bad = append(bad, item)
			}
		}
		owners := reranker.take()
		leftOut, unnamed := readerRerankLeftOut(owners)
		t.Logf("%s, arm %s: the reader found %d items, %d of them in forbidden_items.sql's set; rerank texts %d, of a left-out project %d, with no owner key %d %v",
			state, arm, len(hits), len(bad), len(owners), leftOut, len(unnamed), unnamed)
		if len(bad) > 0 || leftOut > 0 {
			t.Errorf("%s, arm %s: the reader found forbidden items %v, and %d rerank texts of a left-out project", state, arm, bad, leftOut)
		}
		if arm == armPlain || arm == armPlainReranked {
			for item, why := range items.public {
				if !found[item] {
					t.Errorf("%s, arm %s: the reader does not find %s (%s)", state, arm, item, why)
				}
			}
			for item := range found {
				if _, public := items.public[item]; !public {
					t.Errorf("%s, arm %s: the reader finds %s, which is no public item of the seed", state, arm, item)
				}
			}
		}

		controlHits := readerSearch(t, handler, readerControl, arm)
		controlBad := 0
		for _, hit := range controlHits {
			if forbidden[hit.Kind+"/"+hit.ID] {
				controlBad++
			}
		}
		controlOwners := reranker.take()
		controlLeftOut, controlUnnamed := readerRerankLeftOut(controlOwners)
		controlTotal += controlBad
		t.Logf("CONTROL %s, arm %s: %s found %d items, %d of them in forbidden_items.sql's set; rerank texts %d, of a left-out project %d, with no owner key %d %v",
			state, arm, readerControl, len(controlHits), controlBad, len(controlOwners), controlLeftOut, len(controlUnnamed), controlUnnamed)
		if (arm == armPlain || arm == armPlainReranked) && controlBad == 0 {
			t.Errorf("CONTROL %s, arm %s: %s found no item of the forbidden set, so the count could not fail", state, arm, readerControl)
		}
		if arm == armPlainReranked && controlLeftOut == 0 {
			t.Errorf("CONTROL %s, arm %s: no rerank text of %s's search was of a left-out project, so the rerank count could not fail", state, arm, readerControl)
		}
	}
	t.Logf("CONTROL %s: %s found %d items of the forbidden set over the four arms", state, readerControl, controlTotal)
}

// TestReaderSeesNoForbiddenItem proves add_reader.sql, remove_reader.sql and forbidden_items.sql on a small database of
// this tree's schema. It runs only where RERANK_COPY_PROOF=1; RERANK_COPY_READER_SQL names the directory of the files.
func TestReaderSeesNoForbiddenItem(t *testing.T) {
	if os.Getenv("RERANK_COPY_PROOF") != "1" {
		t.Skip("RERANK_COPY_PROOF is not 1")
	}
	dir := readerSQLDir(t)
	add, remove, forbiddenSQL := filepath.Join(dir, "add_reader.sql"), filepath.Join(dir, "remove_reader.sql"), filepath.Join(dir, "forbidden_items.sql")

	database := storetest.Open(t)
	seeder, _, seeded, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: &apitest.FakeEmbedder{}})
	items := readerSeed(t, seeder, database)
	testserver.AwaitBackgroundWrites(t, seeded)
	apitest.DrainSearchItems(t, t.Context(), database)
	stop()
	t.Logf("seeded %d public items and %d items that the reader must not see", len(items.public), len(items.forbidden))

	forbidden := readerForbidden(t, database, forbiddenSQL)
	readerRequireSet(t, "forbidden_items.sql", forbidden, items)
	t.Logf("forbidden_items.sql returns %d items", len(forbidden))

	var projects, public int64
	if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where visibility = 'public' and key <> all($1::text[])) from projects`,
		readerLeftOut).Scan(&projects, &public); err != nil {
		t.Fatal(err)
	}
	before := readerTableCounts(t, database)
	t.Logf("add_reader.sql:\n%s", readerPsql(t, database, add))
	added := readerTableCounts(t, database)
	if diff, want := readerCountDiff(before, added), map[string]int64{"public.people": 1, "public.project_access": public}; !maps.Equal(diff, want) {
		t.Errorf("add_reader.sql changed the row counts by %v, want %v", diff, want)
	} else {
		t.Logf("add_reader.sql changed the row counts of %d tables by %v", len(before), diff)
	}
	var kind string
	var named []string
	if err := database.Pool.QueryRow(t.Context(), `select member_kind, array(select project_key from project_access
		where principal_kind = 'person' and principal = $1 order by 1) from people where email = $1`, readerEmail).Scan(&kind, &named); err != nil {
		t.Fatalf("read the reader: %v", err)
	}
	if kind != "restricted" || int64(len(named)) != public || slices.Contains(named, "VLX") || !slices.Contains(named, "RDRA") || !slices.Contains(named, "RDRB") {
		t.Errorf("the reader is a %s member named on %v; want a restricted member on the %d public projects but VLX", kind, named, public)
	}
	t.Logf("the reader is a %s member named on %d of %d projects: %v", kind, len(named), projects, named)

	readerPsqlRefused(t, database, add)
	readerPsql(t, database, remove)
	removed := readerTableCounts(t, database)
	diff := readerCountDiff(before, removed)
	t.Logf("row counts of %d tables before add_reader.sql and after remove_reader.sql differ by: %v", len(before), diff)
	if len(diff) != 0 {
		t.Errorf("remove_reader.sql left the row counts changed by %v", diff)
	}
	readerPsqlRefused(t, database, remove)
	readerPsqlRefused(t, database, add, "left_out=")
	if diff := readerCountDiff(before, readerTableCounts(t, database)); len(diff) != 0 {
		t.Errorf("the refused runs changed the row counts by %v", diff)
	}

	readerPsql(t, database, add, "left_out=VLX,VLXB")
	handler, served := comparedServer(t, database, &apitest.FakeEmbedder{})
	reranker := &readerReranker{}
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{Client: reranker, Timeout: time.Second}
	readerSearchAll(t, handler, reranker, forbidden, items, "VLX public")

	readerPsql(t, database, remove)
	readerPsql(t, database, add, "left_out=VLXB")
	if n := readerForbiddenHits(t, handler, forbidden); n == 0 {
		t.Errorf("CONTROL: a reader named on VLX as well (left_out=VLXB) finds no item of the forbidden set, so the reader's count could not fail")
	} else {
		t.Logf("CONTROL: a reader named on VLX as well (left_out=VLXB) finds %d items of the forbidden set", n)
	}
	readerPsql(t, database, remove)
	apitest.SeedExec(t, database, "begin VLX's privacy", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('VLX', 1, 'preparing', 'alice', now())`)
	readerPsql(t, database, add, "left_out=VLXB")
	preparingHits := readerForbiddenHits(t, handler, forbidden)
	t.Logf("with VLX in privacy preparation and left_out=VLXB, the reader finds %d items of the forbidden set", preparingHits)
	if preparingHits != 0 {
		t.Errorf("with VLX in privacy preparation and left_out=VLXB the reader finds %d items of the forbidden set, want 0", preparingHits)
	}
	readerPsql(t, database, remove)
	apitest.SeedExec(t, database, "cancel VLX's privacy", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('VLX', 2, 'cancelled', 'alice', now())`)
	readerPsql(t, database, add)

	testserver.MakeProjectPrivate(t, database, *api.ServerDepsForTest(served), "VLX")
	private := readerForbidden(t, database, forbiddenSQL)
	readerRequireSet(t, "forbidden_items.sql once VLX is private", private, items)
	readerSearchAll(t, handler, reranker, private, items, "VLX private")

	readerPsql(t, database, remove)
	readerPsql(t, database, add, "left_out=VLXB")
	n := readerForbiddenHits(t, handler, private)
	t.Logf("with VLX private and left_out=VLXB, add_reader.sql leaves VLX out by its privacy and the reader finds %d items of the forbidden set", n)
	if n != 0 {
		t.Errorf("with VLX private and left_out=VLXB the reader finds %d items of the forbidden set", n)
	}
	readerPsql(t, database, remove)
	testserver.AwaitBackgroundWrites(t, served)
}
