//go:build testhooks

package asks_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func init() {
	askCountFill = func(t *testing.T, database *store.Store) {
		t.Helper()
		worker := &refs.KeptCounts{Pool: database.Pool}
		for range 500 {
			worked, err := worker.Pass(t.Context())
			if err != nil {
				t.Fatalf("a worker's unit: %v", err)
			}
			if !worked {
				return
			}
		}
		t.Fatal("the worker still had work after 500 units")
	}
}

type keptServers struct {
	t        *testing.T
	database *store.Store
	handlers []http.Handler
	workers  []*refs.KeptCounts
}

func newKeptServers(t *testing.T) *keptServers {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	second, err := store.Open(t.Context(), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the second process's store: %v", err)
	}
	testcleanup.Add(t, second.Pool.Close)
	other, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: second})
	return &keptServers{
		t: t, database: database,
		handlers: []http.Handler{handler, other},
		workers:  []*refs.KeptCounts{{Pool: database.Pool}, {Pool: second.Pool}},
	}
}

func (k *keptServers) Settle() {
	k.t.Helper()
	for range 500 {
		worked := false
		for _, worker := range k.workers {
			did, err := worker.Pass(k.t.Context())
			if err != nil {
				k.t.Fatalf("a worker's unit: %v", err)
			}
			worked = worked || did
		}
		if !worked {
			return
		}
	}
	k.t.Fatal("the workers still had work after 500 units")
}

func (k *keptServers) asWorker(statement string, args ...any) {
	k.t.Helper()
	tx, err := k.database.Pool.Begin(k.t.Context())
	if err != nil {
		k.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(k.t.Context()) }()
	if _, err := tx.Exec(k.t.Context(), `set local dispatch.backlink_counts_worker = 'on'`); err != nil {
		k.t.Fatal(err)
	}
	if _, err := tx.Exec(k.t.Context(), statement, args...); err != nil {
		k.t.Fatalf("%s: %v", statement, err)
	}
	if err := tx.Commit(k.t.Context()); err != nil {
		k.t.Fatal(err)
	}
}

func (k *keptServers) Read(handler http.Handler, target, login string) []byte {
	k.t.Helper()
	response := apitest.DispatchRequest(k.t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		k.t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return response.Body.Bytes()
}

func (k *keptServers) expand() {
	k.t.Helper()
	for range 500 {
		var pending bool
		if err := k.database.Pool.QueryRow(k.t.Context(), `select exists (select 1 from backlink_pending)`).Scan(&pending); err != nil {
			k.t.Fatal(err)
		}
		if !pending {
			return
		}
		if _, err := k.workers[0].Pass(k.t.Context()); err != nil {
			k.t.Fatalf("a worker's unit: %v", err)
		}
	}
	k.t.Fatal("a pending row still stood after 500 units")
}

func (k *keptServers) requireAsLive(asks, lists []string, when string) {
	k.t.Helper()
	third, err := store.Open(k.t.Context(), k.database.Pool.Config().ConnString())
	if err != nil {
		k.t.Fatalf("open the third process's store: %v", err)
	}
	defer third.Pool.Close()
	started, _, _, stop := testserver.NewStoppableTestServer(k.t, testserver.TestServerOptions{Store: third})
	defer stop()
	targets := make([]string, 0, len(asks)+len(lists))
	for _, ask := range asks {
		targets = append(targets, "/api/v2/asks/"+ask)
	}
	targets = append(targets, lists...)
	servers := append(slices.Clone(k.handlers), started)
	for _, login := range []string{"alice", "bob"} {
		var probe int64
		if err := k.database.Pool.QueryRow(k.t.Context(), `insert into backlink_pending (kind, key) values ('everything', '') returning id`).Scan(&probe); err != nil {
			k.t.Fatal(err)
		}
		live := make([][]byte, len(targets))
		for index, target := range targets {
			live[index] = k.Read(started, target, login)
		}
		k.asWorker(`delete from backlink_pending where id = $1`, probe)
		var differs []string
		for server, handler := range servers {
			for index, target := range targets {
				if kept := k.Read(handler, target, login); !bytes.Equal(kept, live[index]) {
					differs = append(differs, fmt.Sprintf("server %d's GET %s answers\n\t%s\nwhere the live read answers\n\t%s", server+1, target, kept, live[index]))
				}
			}
		}
		if len(differs) > 0 {
			k.t.Fatalf("%s, as %s (server 3 started after the write):\n%s", when, login, strings.Join(differs, "\n"))
		}
		counted, err := refs.BacklinkCounts(k.t.Context(), k.database.Pool, model.Actor{Kind: "user", ID: login}, "ask", asks, refs.AskBacklinkExclusions)
		if err != nil {
			k.t.Fatal(err)
		}
		for index, ask := range asks {
			if count := askReadCount(k.t, live[index]); count == nil || *count != counted[ask] {
				k.t.Fatalf("%s, GET /api/v2/asks/%s as %s counts %v, want the live statement's %d", when, ask, login, count, counted[ask])
			}
		}
	}
}

func (k *keptServers) mix(issue, stored, marked, unfilled, another string) {
	k.t.Helper()
	k.asWorker(`delete from backlink_counts where target_kind = 'ask' and target_id = $1`, unfilled)
	k.asWorker(`update backlink_counts set definition = 'another build', count = count + 100 where target_kind = 'ask' and target_id = $1`, another)
	k.cite(issue, marked)
	k.expand()
	k.asWorker(`update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, marked)
	k.requireMixed(stored, marked, unfilled, another)
}

func (k *keptServers) cite(issue string, asks ...string) string {
	k.t.Helper()
	cited := make([]string, len(asks))
	for index, ask := range asks {
		cited[index] = "dispatch://" + issue + "/ask/" + ask
	}
	response := apitest.DispatchRequest(k.t, k.handlers[0], http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Waiting on " + strings.Join(cited, " and ") + ".",
	}, "alice")
	if response.Code != http.StatusCreated {
		k.t.Fatalf("a comment citing asks %v: status=%d body=%s", asks, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.WrittenRecord](k.t, response).ID
}

func (k *keptServers) requireMixed(stored, marked, unfilled, another string) {
	k.t.Helper()
	var counted, markedAsks []string
	var pending bool
	var definition string
	if err := k.database.Pool.QueryRow(k.t.Context(), `select
			array(select target_id from backlink_counts where target_kind = 'ask' and target_id = any($1)),
			array(select distinct target_id from backlink_marks where target_kind = 'ask' and target_id = any($1)),
			exists (select 1 from backlink_pending),
			coalesce((select definition from backlink_counts where target_kind = 'ask' and target_id = $2), '')`,
		[]string{stored, marked, unfilled, another}, another).Scan(&counted, &markedAsks, &pending, &definition); err != nil {
		k.t.Fatal(err)
	}
	want := []string{stored, marked, another}
	slices.Sort(want)
	slices.Sort(counted)
	if !slices.Equal(counted, want) || !slices.Equal(markedAsks, []string{marked}) || pending || definition != "another build" {
		k.t.Fatalf("the kept counts hold counts of %v, marks of %v, a pending row %t and ask %s's definition %q; want counts of %v, a mark of %s alone, no pending row and the definition 'another build'",
			counted, markedAsks, pending, another, definition, want, marked)
	}
}

func (k *keptServers) requireListStored(stored string, asks, lists []string, when string) {
	k.t.Helper()
	k.asWorker(`update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, stored)
	defer k.asWorker(`update backlink_counts set count = count - 100 where target_kind = 'ask' and target_id = $1`, stored)
	var differs []string
	for _, login := range []string{"alice", "bob"} {
		want, err := refs.BacklinkCounts(k.t.Context(), k.database.Pool, model.Actor{Kind: "user", ID: login}, "ask", asks, refs.AskBacklinkExclusions)
		if err != nil {
			k.t.Fatal(err)
		}
		want[stored] += 100
		for server, handler := range k.handlers {
			for _, target := range lists {
				listed := apitest.ListedCounts(k.t, k.Read(handler, target, login), asks)
				for _, ask := range asks {
					counts := listed[ask]
					if len(counts) == 0 || slices.ContainsFunc(counts, func(count int) bool { return count != want[ask] }) {
						differs = append(differs, fmt.Sprintf("server %d's GET %s as %s counts ask %s %v, want %d", server+1, target, login, ask, counts, want[ask]))
					}
				}
			}
		}
	}
	if len(differs) > 0 {
		k.t.Fatalf("%s, with ask %s's stored count set 100 too high:\n\t%s", when, stored, strings.Join(differs, "\n\t"))
	}
}

func (k *keptServers) requireStored(ask, when string) {
	k.t.Helper()
	was := askReadCount(k.t, k.Read(k.handlers[0], "/api/v2/asks/"+ask, "alice"))
	k.asWorker(`update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, ask)
	defer k.asWorker(`update backlink_counts set count = count - 100 where target_kind = 'ask' and target_id = $1`, ask)
	for server, handler := range k.handlers {
		if count := askReadCount(k.t, k.Read(handler, "/api/v2/asks/"+ask, "alice")); count == nil || *count != *was+100 {
			k.t.Fatalf("%s, server %d's ask read does not answer the stored count: it counts %v with the count set 100 above %d",
				when, server+1, count, *was)
		}
	}
}

func askReadCount(t *testing.T, body []byte) *int {
	t.Helper()
	var read apitest.AskBacklinkCount
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode the ask read %s: %v", body, err)
	}
	return read.ReferencedByCount
}

type keptCountRow struct {
	count   int64
	keys    []string
	deltas  []int64
	storage string
}

func (k *keptServers) Stored(ask string) keptCountRow {
	k.t.Helper()
	var row keptCountRow
	if err := k.database.Pool.QueryRow(k.t.Context(), `select count, keys, deltas, storage from backlink_counts where target_kind = 'ask' and target_id = $1`,
		ask).Scan(&row.count, &row.keys, &row.deltas, &row.storage); err != nil {
		k.t.Fatalf("read ask %s's stored count: %v", ask, err)
	}
	return row
}

func (k *keptServers) liveCount(ask, login string) int {
	k.t.Helper()
	counted, err := refs.BacklinkCounts(k.t.Context(), k.database.Pool, model.Actor{Kind: "user", ID: login}, "ask", []string{ask}, refs.AskBacklinkExclusions)
	if err != nil {
		k.t.Fatal(err)
	}
	return counted[ask]
}

func (k *keptServers) dump() string {
	k.t.Helper()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(k.t, "pg_dump is not on PATH, and this test dumps the database with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	path := filepath.Join(k.t.TempDir(), "dump")
	if _, err := dbcompare.Client(k.t.Context(), dbcompare.Command{
		Program:     "pg_dump",
		Shown:       "--format=custom",
		DatabaseURL: k.database.Pool.Config().ConnString(),
		Args:        []string{"--format=custom", "--file=" + path},
	}); err != nil {
		k.t.Fatal(err)
	}
	return path
}

func (k *keptServers) restore(path string) time.Time {
	k.t.Helper()
	if _, err := exec.LookPath("pg_restore"); err != nil {
		testdb.SkipOutsideCI(k.t, "pg_restore is not on PATH, and this test restores the database with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	_, err := dbcompare.Client(k.t.Context(), dbcompare.Command{
		Program:     "pg_restore",
		Shown:       "--clean --if-exists",
		DatabaseURL: k.database.Pool.Config().ConnString(),
		Args:        []string{"--clean", "--if-exists", path},
	})
	k.t.Logf("pg_restore --clean --if-exists: %v", err)
	var restored time.Time
	if err := k.database.Pool.QueryRow(k.t.Context(), `select now()`).Scan(&restored); err != nil {
		k.t.Fatal(err)
	}
	return restored
}

func (k *keptServers) requireNewStorage(kept string, since time.Time, when string) {
	k.t.Helper()
	rows, err := k.database.Pool.Query(k.t.Context(), `select target_id, storage from backlink_counts where counted_at > $1`, since)
	if err != nil {
		k.t.Fatal(err)
	}
	counted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Ask, Storage string }])
	if err != nil {
		k.t.Fatal(err)
	}
	if len(counted) == 0 {
		k.t.Fatalf("%s, no worker counted a row since the restore", when)
	}
	for _, row := range counted {
		if row.Storage == kept {
			k.t.Fatalf("%s, ask %s's row was counted under the storage %q, the one the ask's row was counted under before the restore", when, row.Ask, kept)
		}
	}
}

func TestTwoServersAnswerAnAsksKeptCountAsALiveReadAfterEachWrite(t *testing.T) {
	t.Parallel()
	k := newKeptServers(t)
	defer profileKeptCount(t, k.database)()
	handler := k.handlers[0]
	apitest.CreateReferenceAPIProject(t, handler, "KEEP")
	issue := apitest.CreateSpecIssue(t, handler, "KEEP", ":::ask{#stored}\nWhich store?\n:::\n\n:::ask{#marked}\nWhich name?\n:::\n\n"+
		":::ask{#unfilled}\nWhich port?\n:::\n\n:::ask{#another}\nWhich region?\n:::\n")
	waitForOpenQuestions(t, handler, issue.Key, 4)
	testserver.AwaitSettledDocuments(t, k.database)
	stored, marked := apitest.BlockAskID(t, handler, issue.Key, "stored"), apitest.BlockAskID(t, handler, issue.Key, "marked")
	unfilled, another := apitest.BlockAskID(t, handler, issue.Key, "unfilled"), apitest.BlockAskID(t, handler, issue.Key, "another")
	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which release ships first?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := apitest.DecodeBody[apitest.WrittenRecord](t, opened).ID
	address := func(id string) string { return "dispatch://" + issue.Key + "/ask/" + id }
	cited := address(ask)
	issueReads := []string{
		"/api/v1/issues/" + issue.Key, "/api/v2/issues/" + issue.Key + "/decisions?include=open_questions", "/api/v2/issues/" + issue.Key + "/asks",
	}
	lists := append([]string{"/api/v2/me/inbox?waiting_on=anyone"}, issueReads...)
	k.Settle()
	k.requireAsLive([]string{ask}, lists, "after the ask opened")
	k.requireStored(ask, "after the ask opened")

	write := func(what string, method, target string, body any) *apitest.WrittenRecord {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, method, target, body, "alice")
		if response.Code != http.StatusOK && response.Code != http.StatusCreated && response.Code != http.StatusNoContent {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		k.requireAsLive([]string{ask}, lists, "before the workers count "+what)
		k.Settle()
		k.requireAsLive([]string{ask}, lists, "after the workers count "+what)
		k.requireStored(ask, "after the workers count "+what)
		if response.Code == http.StatusNoContent {
			return nil
		}
		written := apitest.DecodeBody[apitest.WrittenRecord](t, response)
		return &written
	}
	comment := write("a comment citing the ask", http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Waiting on " + cited + "."})
	write("the comment citing it twice", http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "Waiting on " + cited + ".\n\nAnd " + cited + "."})
	write("a comment citing the spec's asks", http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Waiting on " + address(stored) + ", " + address(marked) + ", " + address(unfilled) + " and " + address(another) + ".",
	})
	write("a message citing the ask", http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "See " + cited + "."})
	citing := write("another ask citing the ask", http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": "Does " + cited + " hold?"})
	write("the citing ask reworded away", http.MethodPatch, "/api/v2/asks/"+citing.ID, map[string]any{"question": "Does anything hold?"})
	document := testserver.CreateProjectDocument(t, handler, "KEEP", "Rollout notes", "# Rollout notes\n\nWaiting on "+cited+".\n")
	k.requireAsLive([]string{ask}, lists, "before the workers count a document citing the ask")
	k.Settle()
	k.requireAsLive([]string{ask}, lists, "after the workers count a document citing the ask")
	write("the document's citation edited away", http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Waiting on " + cited + ".", "with": "Waiting on nothing."}},
	})
	write("the comment deleted", http.MethodDelete, "/api/v1/comments/"+comment.ID, nil)

	k.mix(issue.Key, stored, marked, unfilled, another)
	spec := []string{stored, marked, unfilled, another}
	const mixed = "with the spec's asks stored, marked, with no count and of another build"
	k.requireAsLive(spec, append(slices.Clone(lists), "/api/v1/issues/"+issue.Key+"/events"), mixed)
	k.requireListStored(stored, spec, append(issueReads, "/api/v1/inbox"), mixed)

	cut := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	if count := apitest.DecodeAnswer[struct {
		Ask apitest.AskBacklinkCount `json:"ask"`
	}](t, k.Read(handler, "/api/v1/asks/"+ask+"?as_of="+cut, "alice")).Ask.ReferencedByCount; count != nil {
		t.Fatalf("a read of the ask at a cut counts %d, want no count", *count)
	}
	k.profileKeptPlanParts(stored, marked, spec)
}

func TestTheInboxAnswersEachAsksStoredCountWhereItIsExact(t *testing.T) {
	t.Parallel()
	k := newKeptServers(t)
	handler := k.handlers[0]
	apitest.CreateReferenceAPIProject(t, handler, "KEEP")
	issue := func(title string) string { return apitest.CreateSpecIssue(t, handler, "KEEP", title).Key }
	open := func(issue, question string) string {
		t.Helper()
		opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": question}, "alice")
		if opened.Code != http.StatusCreated {
			t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
		}
		return apitest.DecodeBody[apitest.WrittenRecord](t, opened).ID
	}
	page := func(issue string) string { return "/api/v2/me/inbox?waiting_on=anyone&issue=" + issue }

	many, one, none := issue("Many asks."), issue("One ask."), issue("No ask.")
	stored, marked := open(many, "Which store?"), open(many, "Which name?")
	unfilled, another := open(many, "Which port?"), open(many, "Which region?")
	asks := []string{stored, marked, unfilled, another}
	alone := open(one, "Which release ships first?")
	reserve := func(comment string) {
		t.Helper()
		apitest.SeedExec(t, k.database, "a comment's block reserved for its author", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('comment_block', 'comment/' || $1 || '#b1', 'paragraph', 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, comment)
	}
	k.cite(many, asks...)
	reserve(k.cite(many, asks...))
	shown := k.cite(one, alone)
	reserve(k.cite(one, alone))
	k.Settle()
	for _, ask := range append(slices.Clone(asks), alone) {
		if alice, bob := k.liveCount(ask, "alice"), k.liveCount(ask, "bob"); bob < 1 || alice <= bob {
			t.Fatalf("ask %s counts %d links for alice and %d for bob, who may not read the comment reserved for alice; want fewer for bob, and at least one", ask, alice, bob)
		}
	}
	k.mix(many, stored, marked, unfilled, another)

	k.requireListStored(stored, asks, []string{page(many)}, "with the page's asks stored, marked, with no count and of another build")
	k.requireListStored(alone, []string{alone}, []string{page(one)}, "with one ask on the page, its count stored")
	requireLive := func(when string) {
		t.Helper()
		for _, login := range []string{"alice", "bob"} {
			live := k.liveCount(alone, login)
			if listed := apitest.ListedCounts(t, k.Read(handler, page(one), login), []string{alone}); !slices.Equal(listed[alone], []int{live}) {
				t.Fatalf("with one ask on the page and %s, %s's page counts %v, want %d", when, login, listed[alone], live)
			}
		}
	}
	reserve(shown)
	requireLive("a citation reserved for its author since the count was stored")
	k.asWorker(`delete from backlink_counts where target_kind = 'ask' and target_id = $1`, alone)
	requireLive("no count stored")
	var empty struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(k.Read(handler, page(none), "alice"), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("a page with no ask holds %s, want no item", empty.Items)
	}
}

func TestTwoServersAnswerAnAsksKeptCountAfterARestore(t *testing.T) {
	t.Parallel()
	k := newKeptServers(t)
	handler := k.handlers[0]
	apitest.CreateReferenceAPIProject(t, handler, "KEEP")
	issue := apitest.CreateSpecIssue(t, handler, "KEEP", ":::ask{#restored}\nWhich store?\n:::\n")
	waitForOpenQuestions(t, handler, issue.Key, 1)
	ask := apitest.BlockAskID(t, handler, issue.Key, "restored")
	cited := "dispatch://" + issue.Key + "/ask/" + ask
	cite := func(what string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Waiting on " + cited + "."}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
	}
	cite("a comment citing the ask")
	testserver.CreateProjectDocument(t, handler, "KEEP", "Rollout notes", "# Rollout notes\n\nWaiting on "+cited+".\n")
	testserver.AwaitSettledDocuments(t, k.database)
	lists := []string{
		"/api/v2/me/inbox?waiting_on=anyone", "/api/v1/issues/" + issue.Key,
		"/api/v2/issues/" + issue.Key + "/decisions?include=open_questions", "/api/v2/issues/" + issue.Key + "/asks",
	}
	asks := []string{ask}
	k.Settle()
	k.requireAsLive(asks, lists, "before the dump")
	k.requireStored(ask, "before the dump")
	dumped := k.liveCount(ask, "alice")
	dump := k.dump()

	establish := func(when string) keptCountRow {
		t.Helper()
		cite("a comment citing the ask " + when)
		k.Settle()
		k.requireAsLive(asks, lists, when)
		k.requireStored(ask, when)
		if count := k.liveCount(ask, "alice"); count == dumped {
			t.Fatalf("%s, the ask counts %d, as in the dump", when, count)
		}
		return k.Stored(ask)
	}

	before := establish("before the first restore")
	restored := k.restore(dump)
	k.requireAsLive(asks, lists, "after the first restore, before any write")
	if count := k.liveCount(ask, "alice"); count != dumped {
		t.Fatalf("after the first restore the ask counts %d, want the dump's %d", count, dumped)
	}
	k.asWorker(`update backlink_counts set count = $2, keys = $3, deltas = $4, storage = $5 where target_kind = 'ask' and target_id = $1`,
		ask, before.count, before.keys, before.deltas, before.storage)
	if put := k.Stored(ask); put.count != before.count || put.storage != before.storage {
		t.Fatalf("the ask's row after the first restore is %+v, want the one it was before, %+v", put, before)
	}
	k.requireAsLive(asks, lists, "after the first restore, with the ask's row as it stood before the restore")

	second := establish("before the second restore")
	k.requireNewStorage(before.storage, restored, "after the first restore")
	restored = k.restore(dump)
	cite("a comment citing the ask after the second restore")
	k.Settle()
	k.requireNewStorage(second.storage, restored, "after the second restore")
	k.requireAsLive(asks, lists, "after the second restore and the first write after it counted")
	k.requireStored(ask, "after the second restore and the first write after it counted")
	cite("one more comment citing the ask after the second restore")
	k.requireAsLive(asks, lists, "before the workers count one more write after the second restore")
	k.Settle()
	k.requireAsLive(asks, lists, "after the workers count one more write after the second restore")
	k.requireStored(ask, "after the workers count one more write after the second restore")
}

// profileKeptCount records the complete top-level statement counters for the
// fixture database across the original case. Other parallel cases use other databases.
func profileKeptCount(t *testing.T, database *store.Store) func() {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("create statement statistics extension: %v", err)
	}
	where := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if where == "" {
		t.Fatal("statement statistics output directory is missing")
	}
	var controlled int
	if err := database.Pool.QueryRow(ctx, `select 7492 as kept_count_profile_control from pg_sleep(0.05)`).Scan(&controlled); err != nil || controlled != 7492 {
		t.Fatalf("statement statistics control returned %d, error=%v", controlled, err)
	}
	var calls, plans int64
	var plan, exec float64
	if err := database.Pool.QueryRow(ctx, `
		select calls, plans, total_plan_time, total_exec_time
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database())
		  and toplevel and query like 'select % as kept_count_profile_control from pg_sleep(%)'
	`).Scan(&calls, &plans, &plan, &exec); err != nil || calls != 1 || plans != 1 || plan <= 0 || exec < 45 {
		t.Fatalf("statement statistics control: calls=%d plans=%d planning=%.3fms execution=%.3fms error=%v", calls, plans, plan, exec, err)
	}
	t.Logf("kept count profile control: calls=%d plans=%d planning=%.3fms execution=%.3fms", calls, plans, plan, exec)
	snapshotKeptCountStats(t, database, filepath.Join(where, "kept-stats-before.json"))
	return func() {
		snapshotKeptCountStats(t, database, filepath.Join(where, "kept-stats-after.json"))
	}
}

func snapshotKeptCountStats(t *testing.T, database *store.Store, path string) {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(t.Context(), `
		select json_build_object('dealloc', (select dealloc from pg_stat_statements_info),
		    'statements', json_agg(s order by s.queryid))
		from (
		    select queryid::text, sum(calls)::bigint as calls, sum(plans)::bigint as plans,
		           sum(total_plan_time)::float8 as plan_ms, sum(total_exec_time)::float8 as exec_ms,
		           sum(shared_blks_hit)::bigint as hits, sum(shared_blks_read)::bigint as reads,
		           min(query) as query
		    from pg_stat_statements
		    where dbid = (select oid from pg_database where datname = current_database()) and toplevel
		    group by queryid
		) s
	`).Scan(&raw); err != nil {
		t.Fatalf("capture statement statistics: %v", err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatalf("write statement statistics: %v", err)
	}
}

func (k *keptServers) profileKeptPlanParts(stored, marked string, mixed []string) {
	k.t.Helper()
	ctx := k.t.Context()
	tx, err := k.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		k.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	measure := func(sql string, args []any) keptPlanMeasurement {
		var raw []byte
		queryArgs := append([]any{pgx.QueryExecModeDescribeExec}, args...)
		if err := tx.QueryRow(ctx, `explain (analyze, buffers, timing off, format json) `+sql, queryArgs...).Scan(&raw); err != nil {
			k.t.Fatal(err)
		}
		var result []keptPlanMeasurement
		if err := json.Unmarshal(raw, &result); err != nil || len(result) != 1 || result[0].Plan.Node == "" || result[0].PlanningMS <= 0 || result[0].ExecutionMS <= 0 {
			k.t.Fatalf("missing executed PostgreSQL plan and clocks: %s, %v", raw, err)
		}
		return result[0]
	}
	control := measure(`select 7493 as kept_count_parts_control from pg_sleep(0.05)`, nil)
	if control.Plan.Loops != 1 || control.ExecutionMS < 45 {
		k.t.Fatalf("kept-count planner parts control did not execute the delay: %+v", control)
	}
	k.t.Logf("kept-count planner parts control: plan=%.3fms execute=%.3fms", control.PlanningMS, control.ExecutionMS)

	cases := []struct {
		name string
		ids  []string
	}{
		{"stored", []string{stored}},
		{"marked", []string{marked}},
		{"mixed", mixed},
	}
	for _, login := range []string{"alice", "bob"} {
		for _, c := range cases {
			var batch pgx.Batch
			who := model.Actor{Kind: "user", ID: login}
			if err := refs.QueueAskBacklinkCounts(ctx, &batch, who, c.ids, map[string]int{}); err != nil {
				k.t.Fatal(err)
			}
			var queries []*pgx.QueuedQuery
			for _, q := range batch.QueuedQueries {
				if strings.HasPrefix(q.SQL, "with pending_rows as materialized (") {
					queries = append(queries, q)
				}
			}
			if len(queries) != 1 || len(queries[0].Arguments) != 4 {
				k.t.Fatalf("expected one actual kept-count statement for %s/%s, saw %d", login, c.name, len(queries))
			}
			query := queries[0]
			storedOnly, tail, ok := strings.Cut(query.SQL, "\n\tunion all\n\tselect live.to_id, live.count from (")
			if !ok || !strings.Contains(tail, "live (to_id, count)") {
				k.t.Fatalf("could not isolate the stored branch of %s/%s", login, c.name)
			}
			storedOnly = strings.Replace(storedOnly, "with pending_rows", "with probe_arg_types as (select $2::text[] as kinds, $4::text[] as excluded), pending_rows", 1)
			presenceCTEs, afterPresence, found := strings.Cut(storedOnly, "select s.id, s.count::int from stored s where s.count <> 0")
			if !found || strings.TrimSpace(afterPresence) != "" {
				k.t.Fatalf("could not isolate stored presence for %s/%s", login, c.name)
			}
			presenceSQL := presenceCTEs + "select count(*) from stored"
			var rows int
			args := append([]any{pgx.QueryExecModeDescribeExec}, query.Arguments...)
			if err := tx.QueryRow(ctx, presenceSQL, args...).Scan(&rows); err != nil {
				k.t.Fatal(err)
			}
			want := 1
			if c.name == "marked" {
				want = 0
			}
			if rows != want {
				k.t.Fatalf("planned %s/%s with %d usable kept counts, want %d", login, c.name, rows, want)
			}
			k.t.Logf("kept-count planner parts presence: viewer=%s state=%s usable=%d keys=%d", login, c.name, rows, len(c.ids))
			remove := func(sql, start, end string) string {
				k.t.Helper()
				head, tail, found := strings.Cut(sql, start)
				_, endOfPredicate, ended := strings.Cut(tail, end)
				if !found || !ended {
					k.t.Fatalf("missing planner ablation boundaries for %q", start)
				}
				return head + end + endOfPredicate
			}
			variants := []struct {
				name, sql string
			}{
				{"full", query.SQL},
				{"stored-only", storedOnly},
				{"stored-without-pending", remove(storedOnly, "\n\t\t\tand (select count(*) from pending_rows) <= ", "\n\t)")},
				{"stored-without-identity", remove(storedOnly, "\n\t\t\tand c.storage = ", "\n\t\t\tand not exists (select 1 from backlink_marks")},
			}
			for sample := range 5 {
				for index := range variants {
					v := variants[(sample+index)%len(variants)]
					m := measure(v.sql, query.Arguments)
					k.t.Logf("kept-count planner parts: viewer=%s state=%s variant=%s sample=%d plan=%.3fms execute=%.3fms hits=%d reads=%d", login, c.name, v.name, sample+1, m.PlanningMS, m.ExecutionMS, m.Plan.Hits, m.Plan.Reads)
				}
			}
		}
	}
}

type keptPlanMeasurement struct {
	PlanningMS  float64 `json:"Planning Time"`
	ExecutionMS float64 `json:"Execution Time"`
	Plan        struct {
		Node  string `json:"Node Type"`
		Loops int    `json:"Actual Loops"`
		Hits  int    `json:"Shared Hit Blocks"`
		Reads int    `json:"Shared Read Blocks"`
	} `json:"Plan"`
}
