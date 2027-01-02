package onesource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

type board struct {
	mu       sync.Mutex
	comments map[string]string
	open     map[string]bool
	runs     map[string]string
	word     string
	refuses  string
	touched  []string
	opened   []string
	going    func(id string)
	stored   *pgx.Conn
	names    []string
	messages map[string]string
	replies  int
}

func (b *board) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var body struct {
		Actor struct{ ID string }
		Ops   []struct{ Find, With string }

		Status, Name, Content string
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	who := r.Header.Get("X-Dispatch-User") + body.Actor.ID
	if r.Header.Get("DPoP") != "" {
		who = r.Header.Get("Authorization")
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	kind, id, last := parts[2], parts[min(3, len(parts)-1)], parts[len(parts)-1]
	made := func() string { return uuid.NewString() }
	answer := func(status int, id string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
	}
	switch {
	case b.refuses != "" && strings.HasSuffix(r.Method+" "+r.URL.Path, b.refuses):
		answer(http.StatusInternalServerError, "")
	case kind == "issues" && r.Method == http.MethodPatch && body.Status == "todo":
		b.opened = append(b.opened, id)
		answer(http.StatusOK, id)
	case kind == "issues" && last == "messages", kind == "messages" && last == "reply" && b.messages[id] != "" && r.Header.Get("DPoP") != "":
		if last == "reply" {
			b.replies++
		}
		id := made()
		b.messages[id] = who
		answer(http.StatusCreated, id)
	case kind == "messages" && b.messages[id] == who && r.Method == http.MethodDelete:
		delete(b.messages, id)
		w.WriteHeader(http.StatusNoContent)
	case kind == "messages" && b.messages[id] == who && r.Method == http.MethodPatch:
		answer(http.StatusOK, id)
	case kind == "issues" && last == "comments", kind == "artifacts" && last == "comments":
		id := made()
		b.comments[id], b.touched = who, append(b.touched, parts[3])
		b.store(r.Context(), `insert into comments (issue_key) values ($1)`, parts[3])
		answer(http.StatusCreated, id)
	case kind == "issues" && last == "artifacts" && body.Content != "" && who != "" && !slices.Contains(b.names, body.Name):
		b.names, b.touched = append(b.names, body.Name), append(b.touched, parts[3])
		_ = json.NewEncoder(w).Encode(map[string]any{"artifact": map[string]string{"id": made()}})
	case last == "asks":
		id := made()
		b.open[id], b.touched = true, append(b.touched, parts[3])
		b.store(r.Context(), `insert into asks (issue_key) values ($1)`, parts[3])
		answer(http.StatusCreated, id)
	case last == "going-requests":
		id := made()
		if b.going != nil {
			b.going(id)
		}
		answer(http.StatusCreated, id)
	case last == "going-runs":
		id := made()
		b.runs[id] = who
		answer(http.StatusCreated, id)
	case kind == "going-runs" && b.runs[id] == who:
		delete(b.runs, id)
		answer(http.StatusOK, id)
	case kind == "artifacts" && last == "edits" && body.Ops[0].Find == b.word:
		b.word = body.Ops[0].With
		answer(http.StatusOK, "")
	case kind == "comments" && b.comments[id] == who && r.Method == http.MethodDelete:
		delete(b.comments, id)
		w.WriteHeader(http.StatusNoContent)
	case kind == "comments" && b.comments[id] != "" && r.Method != http.MethodDelete:
		answer(http.StatusOK, id)
	case kind == "asks" && b.open[id] && slices.Contains([]string{"resolve", "answer", "decline"}, last):
		delete(b.open, id)
		answer(http.StatusOK, id)
	case kind == "asks" && b.open[id] && r.Method == http.MethodPatch:
		answer(http.StatusOK, id)
	case kind == "asks" && b.open[id] && len(parts) == 6:
		w.WriteHeader(http.StatusNoContent)
	default:
		answer(http.StatusNotFound, "")
	}
}

func (b *board) store(ctx context.Context, sql, issue string) {
	if b.stored != nil {
		if _, err := b.stored.Exec(ctx, sql, issue); err != nil {
			b.touched = append(b.touched, err.Error())
		}
	}
}

func shopOn(t *testing.T, b *board) *onesource.Shop {
	t.Helper()
	b.comments, b.open, b.runs, b.word = map[string]string{}, map[string]bool{}, map[string]string{}, "alpha"
	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	return &onesource.Shop{
		Client: onesource.NewClient(server.URL, "", &signin.People{}), Issues: []string{"ONE-1", "ONE-2"}, Documents: []string{"a-document"},
		Person: "writer@here.invalid", People: []string{"first@here.invalid", "second@here.invalid"}, Session: "a-session", Marked: "the-marked",
	}
}

func TestTheWritesAnswerAndLeaveNothingBehind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &board{}
	shop := shopOn(t, b)
	writes := onesource.BesideLoad(onesource.Writes())
	if len(writes) != 20 {
		t.Errorf("%d writes; want the 20 of the program", len(writes))
	}
	for _, write := range writes {
		calls, err := write.Make(ctx, shop, 3)
		if err != nil {
			t.Fatalf("%s: %v", write.Name, err)
		}
		for i, call := range calls {
			answer, err := shop.Client.Do(ctx, call)
			if err != nil {
				t.Fatalf("%s, number %d: %v", write.Name, i+1, err)
			}
			shop.Made(call, answer)
		}
	}
	if len(b.comments) == 0 || len(b.open) == 0 || len(b.runs) == 0 {
		t.Fatalf("%d comments, %d questions, %d runs stand before the clean; the test shows nothing", len(b.comments), len(b.open), len(b.runs))
	}
	if left, err := shop.Clean(ctx); err != nil || left != 0 {
		t.Errorf("the clean leaves %d: %v", left, err)
	}
	if len(b.comments) > 0 || len(b.open) > 0 || len(b.runs) > 0 {
		t.Errorf("%d comments, %d questions, %d runs are left", len(b.comments), len(b.open), len(b.runs))
	}
	for _, place := range b.touched {
		if !slices.Contains([]string{"ONE-1", "ONE-2", "a-document"}, place) {
			t.Errorf("a write went to %s, which is none of the shop's", place)
		}
	}
}

func placed(t *testing.T) *pgx.Conn {
	t.Helper()
	conn := connected(t)
	mustExec(t, conn, `alter table public.comments rename to gone_1; alter table public.asks rename to gone_2; alter table public.issues rename to gone_3; alter table public.artifacts rename to gone_4; alter table public.projects rename to gone_5;
		create table public.projects (key text, visibility text); create table public.issues (key text, project_key text, status text);
		create table public.comments (issue_key text, artifact_id uuid); create table public.asks (issue_key text, artifact_id uuid, id uuid default gen_random_uuid());
		create table public.artifacts (id uuid, issue_key text, project_key text, name text, created_at timestamptz default now());
		insert into public.projects values ('ONE', 'public'), ('HID', 'private');
		insert into public.issues values ('ONE-1', 'ONE', 'todo'), ('ONE-2', 'ONE', 'in_progress'), ('ONE-3', 'ONE', 'done'), ('ONE-4', 'ONE', 'todo'), ('ONE-5', 'ONE', 'todo'), ('HID-1', 'HID', 'todo');
		insert into public.comments (issue_key) select key from (values ('ONE-1', 6), ('ONE-3', 50), ('ONE-4', 2), ('HID-1', 40)) x(key, many), generate_series(1, many);
		insert into public.asks (issue_key) select key from (values ('ONE-1', 4), ('ONE-2', 9), ('ONE-4', 1)) x(key, many), generate_series(1, many);
		insert into public.artifacts (id, issue_key, project_key, name) values ('`+loose+`', null, 'ONE', 'loose'), ('`+another+`', null, 'ONE', 'another'), (gen_random_uuid(), 'ONE-1', 'ONE', 'bound'),
			(gen_random_uuid(), null, 'HID', 'hidden'), (gen_random_uuid(), null, 'ONE', 'measures-10253.md');
		insert into public.comments (artifact_id) select id from public.artifacts a join (values ('loose', 8), ('another', 5), ('bound', 20), ('hidden', 30), ('measures-10253.md', 500)) x(name, many) using (name), generate_series(1, many)`)
	return conn
}

const (
	loose   = "0197c5a4-1111-7abc-8def-0123456789ab"
	another = "0197c5a4-2222-7abc-8def-0123456789ab"
)

func TestTheWritesGoToTheLargestPlacesThatNoListTakes(t *testing.T) {
	t.Parallel()
	conn := placed(t)
	for _, c := range []struct {
		name              string
		taken             []string
		issues, documents onesource.Places
		smaller           *onesource.Met
		alone             []onesource.Alike
	}{
		{"no list takes one", nil, onesource.Places{IDs: []string{"ONE-2"}, Rows: 9, Largest: 10}, onesource.Places{IDs: []string{loose, another}, Rows: 8, Largest: 8}, nil,
			[]onesource.Alike{{Place: 1, IDs: []string{"ONE-1"}, Comments: 6, Questions: 4}, {Place: 3, IDs: []string{"ONE-4"}, Comments: 2, Questions: 1}}},
		{"the lists take the largest, and the next one has nine tenths of it", []string{"ONE-1", loose}, onesource.Places{IDs: []string{"ONE-4"}, Rows: 3, Largest: 10},
			onesource.Places{IDs: []string{another}, Rows: 5, Largest: 8}, &onesource.Met{Rows: 5, Largest: 8}, []onesource.Alike{{Place: 1, IDs: []string{"ONE-2"}, Questions: 9}}},
		{"the lists take both large ones and each document", []string{"ONE-1", "ONE-2", loose, another}, onesource.Places{IDs: []string{"ONE-4"}, Rows: 3, Largest: 10}, onesource.Places{Largest: 8}, &onesource.Met{Largest: 8},
			[]onesource.Alike{{Place: 1, IDs: []string{"ONE-4"}, Comments: 2, Questions: 1}}},
	} {
		stock, err := onesource.Stocked(t.Context(), conn, c.taken)
		if err != nil {
			t.Fatal(err)
		}
		if got := stock.Issues; !slices.Equal(got.IDs, c.issues.IDs) || got.Rows != c.issues.Rows || got.Largest != c.issues.Largest || !reflect.DeepEqual(stock.Alone, c.alone) {
			t.Errorf("%s: the issues are %+v, and %+v for the writes alone; want %+v and %+v", c.name, got, stock.Alone, c.issues, c.alone)
		}
		if got := stock.Documents; !slices.Equal(got.IDs, c.documents.IDs) || got.Rows != c.documents.Rows || got.Largest != c.documents.Largest || !reflect.DeepEqual(onesource.Smaller(got), c.smaller) {
			t.Errorf("%s: the documents are %+v; want %+v", c.name, got, c.documents)
		}
	}
	if _, err := onesource.Stocked(t.Context(), conn, []string{"ONE-1", "ONE-2", "ONE-4"}); err == nil || !strings.Contains(err.Error(), "no open issue for the writes") {
		t.Errorf("with no issue left: %v", err)
	}
	mustExec(t, conn, `insert into public.artifacts (id, project_key, name) select ('00000000-0000-7000-8000-' || lpad(n::text, 12, '0'))::uuid, 'ONE', 'small ' || n from generate_series(1, 12) n;
		insert into public.comments (artifact_id) select id from public.artifacts where name like 'small %'`)
	stock, err := onesource.Stocked(t.Context(), conn, nil)
	if err != nil || len(stock.Documents.IDs) != 10 || !slices.Equal(stock.Documents.IDs[:2], []string{loose, another}) {
		t.Errorf("of 14 documents it takes %q, %v; want ten, and the two largest first", stock.Documents.IDs, err)
	}
	if stock.Follower != (onesource.Follower{}) {
		t.Errorf("without a fact it takes %+v; want no session", stock.Follower)
	}
	mustExec(t, conn, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'ask', id::text, 'followed_by', f.kind, f.who, now(), '{}'::jsonb, 0 from (select id, row_number() over (order by id) as n from public.asks) a
			join (values ('session', 'follows few', 1, 3), ('session', 'follows many', 4, 8), ('session', 'measures-10253-of-a-run', 1, 14), ('person', 'somebody', 1, 14)) f(kind, who, first, last) on a.n between f.first and f.last
		union all select 'comment', gen_random_uuid()::text, 'followed_by', 'session', 'follows few', now(), '{}'::jsonb, 0 from generate_series(1, 9)`)
	stock, err = onesource.Stocked(t.Context(), conn, nil)
	if want := (onesource.Follower{Session: "follows many", Facts: 5}); err != nil || stock.Follower != want {
		t.Errorf("the session with the most follows is %+v, %v; want %+v", stock.Follower, err, want)
	}
}

func TestThePassesOfTheWritesGetIssuesOfOneSize(t *testing.T) {
	t.Parallel()
	conn := placed(t)
	mustExec(t, conn, `truncate public.comments, public.asks, public.issues;
		insert into public.issues select 'ONE-' || n, 'ONE', 'todo' from generate_series(1, 90) n;
		insert into public.comments (issue_key) select 'ONE-' || n from generate_series(1, 90) n, generate_series(1, 200 - 10 * ((n - 1) % 15));
		insert into public.asks (issue_key) select 'ONE-' || n from generate_series(1, 90) n, generate_series(1, 20)`)
	stock, err := onesource.Stocked(t.Context(), conn, []string{"ONE-1"})
	if err != nil || len(stock.Alone) != 2 {
		t.Fatalf("%+v, %v; want two groups", stock.Alone, err)
	}
	like := func(n int) (ids []string) {
		for copied := n; copied <= 90; copied += 15 {
			if copied != 1 {
				ids = append(ids, fmt.Sprintf("ONE-%d", copied))
			}
		}
		return ids
	}
	if want := (onesource.Stand{Issue: "ONE-1", Comments: 200, Questions: 20}); stock.Most != want {
		t.Errorf("the largest issue is %+v; want %+v, which a list reads", stock.Most, want)
	}
	first, second := stock.Alone[0], stock.Alone[1]
	if len(first.IDs) != 10 || !sameOf(first.IDs[:5], like(1)) || first.Place != 1 || first.Comments != 200 || first.Questions != 20 {
		t.Errorf("for the largest issue the passes get %+v; want its five other copies first", first)
	}
	if len(second.IDs) != 10 || !sameOf(second.IDs[:6], like(6)) || second.Place != 31 || second.Comments != 160 || second.Questions != 20 {
		t.Errorf("for the one in the middle the passes get %+v; want its six copies first", second)
	}
	if len(stock.Issues.IDs) != 40 || slices.ContainsFunc(stock.Issues.IDs, func(id string) bool { return slices.Contains(first.IDs, id) || slices.Contains(second.IDs, id) }) {
		t.Errorf("beside the load the writes go to %q; want forty others", stock.Issues.IDs)
	}
}

func sameOf(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func TestEachPassOfTheWritesFindsAsManyRowsAsTheOneBefore(t *testing.T) {
	t.Parallel()
	conn := placed(t)
	mustExec(t, conn, `truncate public.comments, public.asks; insert into public.comments (issue_key) select key from (values ('ONE-1', 5), ('ONE-2', 5), ('ONE-4', 2)) x(key, many), generate_series(1, many);
		insert into public.asks (issue_key) select key from (values ('ONE-1', 3), ('ONE-2', 3), ('ONE-4', 1)) x(key, many), generate_series(1, many)`)
	b := &board{stored: conn}
	shop := shopOn(t, b)
	group := onesource.Alike{Place: 1, IDs: []string{"ONE-1", "ONE-2", "ONE-4"}, Comments: 5, Questions: 3}
	var last int64
	for _, pass := range []struct{ issue, leaves, says string }{
		{"ONE-1", `insert into public.asks (issue_key) select 'ONE-1' from generate_series(1, 4)`, `"filled_up":0,"more_than_the_group":0`},
		{"ONE-2", `insert into public.comments (issue_key) values ('ONE-2')`, `"filled_up":0,"more_than_the_group":0`},
		{"ONE-4", `insert into public.comments (issue_key) select 'ONE-4' from generate_series(1, 2)`, `"filled_up":5,"more_than_the_group":0`},
		{"ONE-2", `select 1`, `"filled_up":0,"more_than_the_group":1`},
	} {
		var log bytes.Buffer
		stand, err := shop.Level(t.Context(), onesource.NewLog(&log, time.Now), conn, group)
		if err != nil || stand.Issue != pass.issue || !strings.Contains(log.String(), pass.says) {
			t.Errorf("a pass goes to %q, %v, and says %q; want %s with %s", stand.Issue, err, log.String(), pass.issue, pass.says)
		}
		var comments, questions int64
		if err := conn.QueryRow(t.Context(), `select (select count(*) from public.comments where issue_key = $1), (select count(*) from public.asks where issue_key = $1)`, pass.issue).Scan(&comments, &questions); err != nil {
			t.Fatal(err)
		}
		if comments < group.Comments || questions < group.Questions || comments != stand.Comments || questions != stand.Questions {
			t.Errorf("the pass on %s finds %d comments and %d questions, and names %+v; want the same, 5 and 3 at least", pass.issue, comments, questions, stand)
		}
		if comments+questions < last {
			t.Errorf("the pass on %s finds %d comments and questions; want no fewer than the %d of the pass before", pass.issue, comments+questions, last)
		}
		last = comments + questions
		mustExec(t, conn, pass.leaves)
	}
	if len(b.open) != 0 || len(b.comments) != 3 {
		t.Errorf("%d questions are open and %d comments stand; want each question closed that filled an issue up, and its 3 comments", len(b.open), len(b.comments))
	}
}

func TestThePassOverShortAnswersFindsAsManyWithTwoBuilds(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `create temp table graph_nodes (kind text, state text, attributes jsonb);
		insert into graph_nodes select 'interaction', case n when 1 then 'gone' else 'ended' end, '{"source": "going_requests"}' from generate_series(1, 6) n;
		insert into graph_nodes values ('interaction', 'ended', '{"source": "going_runs"}')`)
	b := &board{}
	shop := shopOn(t, b)
	b.going = func(string) {
		mustExec(t, conn, `insert into graph_nodes values ('interaction', 'asked', '{"source": "going_requests"}')`)
	}
	for _, c := range []struct{ asked, want int64 }{{0, 35}, {35, 35}, {40, 40}, {20, 40}} {
		if stand, err := onesource.Holding(t.Context(), conn, shop, c.asked); err != nil || stand != c.want {
			t.Errorf("asked for %d, %d short answers stand, %v; want %d", c.asked, stand, err, c.want)
		}
	}
}

func TestEachWriteAloneHasAnAgentOfItsOwnAndTheLoadHasSixty(t *testing.T) {
	t.Parallel()
	b := &board{}
	shop := shopOn(t, b)
	ask := onesource.Writes()[1]
	if ask.Name != "a comment by an agent" {
		t.Fatalf("the second write is %q", ask.Name)
	}
	authors := func(n int, one func()) int {
		b.comments = map[string]string{}
		for range n {
			one()
		}
		seen := map[string]bool{}
		for _, who := range b.comments {
			if seen[who] = true; !strings.HasPrefix(who, "a-session-") {
				t.Errorf("an agent is %q; want the name of the shop first", who)
			}
		}
		return len(seen)
	}
	alone := authors(70, func() {
		own := shop.Newcomer()
		calls, err := ask.Make(t.Context(), own, 1)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := shop.Client.Do(t.Context(), calls[0])
		if err != nil {
			t.Fatal(err)
		}
		own.Made(calls[0], answer)
	})
	if left, err := shop.Clean(t.Context()); alone != 70 || left != 0 || err != nil || len(b.comments) != 0 {
		t.Errorf("70 writes alone are by %d agents, and the shop leaves %d of them, %d, %v; want 70 and none", alone, len(b.comments), left, err)
	}
	beside := authors(130, func() {
		timed, err := onesource.WriteInTurn(t.Context(), shop, ask)
		if err != nil {
			t.Fatal(err)
		}
		if took, err := timed(t.Context()); err != nil || took <= 0 {
			t.Fatalf("a write beside the load takes %s, %v", took, err)
		}
	})
	if left, err := shop.Clean(t.Context()); beside != 60 || left != 0 || err != nil || len(b.comments) != 0 {
		t.Errorf("130 writes beside the load are by %d agents, and the shop leaves %d of them, %d, %v; want 60 and none", beside, len(b.comments), left, err)
	}
}

func TestEachBuildWritesToTheSamePlaces(t *testing.T) {
	t.Parallel()
	conn := placed(t)
	b := &board{}
	client := shopOn(t, b).Client
	mustExec(t, conn, `insert into public.issues values ('ONE-6', 'ONE', 'done')`)
	stock := onesource.Stock{Issues: onesource.Places{IDs: []string{"ONE-3", "ONE-4"}}, Documents: onesource.Places{IDs: []string{another}}, Alone: []onesource.Alike{{IDs: []string{"ONE-1", "ONE-6"}}}}
	shop, err := onesource.OpenShop(t.Context(), conn, client, "someone@here.invalid", stock)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(shop.Issues, stock.Issues.IDs) || !slices.Equal(shop.Documents, stock.Documents.IDs) || !slices.Equal(slices.Sorted(slices.Values(b.opened)), []string{"ONE-3", "ONE-6"}) {
		t.Errorf("the shop writes to %v and %v after it opened %v; want what was chosen, with both closed issues open again", shop.Issues, shop.Documents, b.opened)
	}
	b.refuses = "/ONE-3"
	if _, err := onesource.OpenShop(t.Context(), conn, client, "someone@here.invalid", stock); err == nil || !strings.Contains(err.Error(), "opening an issue for the writes again") {
		t.Errorf("an issue that does not open again: %v", err)
	}
	stock.Documents.IDs = nil
	b.refuses = ""
	if shop, err = onesource.OpenShop(t.Context(), conn, client, "someone@here.invalid", stock); err != nil || len(shop.Documents) != 1 || shop.Documents[0] != shop.Marked {
		t.Errorf("with no document left the shop writes to %v, %v; want its own", shop.Documents, err)
	}
}

func TestANewerShortAnswerIsAskedForWhileTheAnswerGoesOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn := connected(t)
	mustExec(t, conn, `alter table public.going_requests rename to gone_1; create table public.going_requests (id uuid primary key, code text not null); drop view if exists public.going_request_facts; create view public.going_request_facts as select id::text as id, code from public.going_requests`)
	for _, statement := range []string{`select code from going_requests r where r.id = $1`, `select code from going_requests r where r.id = $1::text::uuid`, `select code from going_request_facts r where r.id = $1::uuid::text`} {
		tap, err := onesource.OpenTap(ctx, conn.Config().Copy())
		if err != nil {
			t.Fatal(err)
		}
		defer tap.Close()
		server, err := pgx.Connect(ctx, tap.DSN())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = server.Close(ctx) }()
		first := uuid.NewString()
		sent := tap.During(func() {
			mustExec(t, server, `select count(*) from going_requests where code <> $1`, "x")
			mustExec(t, server, statement, first)
			mustExec(t, server, statement, first)
			mustExec(t, server, statement, uuid.NewString())
		})
		newer, err := onesource.NewerIn(sent, first, 2)
		if err != nil {
			t.Fatal(err)
		}
		if onesource.OfOneRun(sent[0]) || !onesource.OfOneRun(sent[1]) {
			t.Error("the statement with a run's id is no statement of one run, or the one without it is")
		}
		two := tap.During(func() {
			for range 2 {
				mustExec(t, server, `select count(*) from going_requests where id = $1`, first)
			}
		})
		for name, other := range map[string][]onesource.Sent{"no statement names the run": sent[:1], "it came once": sent[:2], "two statements name it": slices.Concat(sent, two)} {
			if _, err := onesource.NewerIn(other, first, 2); err == nil {
				t.Errorf("%s, and the program takes one", name)
			}
		}
		direct, err := tap.Direct(ctx, sent[0])
		if err != nil {
			t.Fatal(err)
		}
		defer direct.Close(ctx)
		b := &board{}
		shop := shopOn(t, b)
		timed, err := onesource.NewerPace(newer, shop, direct).Ready(ctx)
		if err != nil {
			t.Fatal(err)
		}
		insert := func(code string) func(string) {
			return func(id string) { mustExec(t, conn, `insert into going_requests values ($1, $2)`, id, code) }
		}
		for name, c := range map[string]struct {
			going func(string)
			says  string
		}{
			"the answer goes on":      {insert(""), ""},
			"the answer has ended":    {insert("stopped"), onesource.ErrLeftOut.Error()},
			"the answer is not there": {nil, "the short answer that a server asks for is gone"},
		} {
			b.going = c.going
			took, err := timed(ctx)
			if c.says == "" && (err != nil || took <= 0) || c.says != "" && (err == nil || err.Error() != c.says) {
				t.Errorf("%s: %s, %v; want %q", name, took, err, c.says)
			}
		}

		for _, ends := range []int{2, 5} {
			b.going = insert("")
			tries := 0
			err := onesource.WhileItGoes(ctx, newer, shop, direct, func(run string) error {
				if tries++; tries <= ends {
					mustExec(t, conn, `update going_requests set code = 'done' where id = $1`, run)
				}
				return nil
			})
			if ends == 2 && (err != nil || tries != 3) || ends == 5 && (err == nil || tries != 5) {
				t.Errorf("with %d answers that end too early the program tries %d times and ends with %v", ends, tries, err)
			}
		}
	}
}

func TestTheTimeOfAShortAnswerEndsWithItsFirstByte(t *testing.T) {
	t.Parallel()
	const open = time.Second
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		time.Sleep(open)
	}))
	defer server.Close()
	people, err := signin.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	acts := &onesource.Acts{Client: onesource.NewClient(server.URL, "token", people)}
	began := time.Now()
	if err := onesource.Stream(context.Background(), acts, "a-person@one.example", "1"); err != nil {
		t.Fatal(err)
	}
	if all, done := time.Since(began), acts.Done(); len(done) != 1 || done[0].Took > all-open/2 {
		t.Errorf("the acts are %+v, of a request that lasted %s and was open for %s after its first byte", done, all, open)
	}
}

func TestAWriteWithNoIssueRunsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &board{}
	shop := shopOn(t, b)
	for _, write := range onesource.BesideLoad(onesource.Writes()) {
		b.touched = nil
		calls, err := write.Make(ctx, shop, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := shop.Client.Do(ctx, calls[0]); err != nil {
			t.Fatal(err)
		}
		onIssue := slices.ContainsFunc(b.touched, func(place string) bool { return strings.HasPrefix(place, "ONE-") })
		if write.Once == onIssue {
			t.Errorf("%s runs once: %v, and goes to an issue: %v", write.Name, write.Once, onIssue)
		}
	}
}

func TestACleanSaysHowMuchItLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &board{}
	shop := shopOn(t, b)
	for _, write := range onesource.BesideLoad(onesource.Writes()) {
		if _, err := write.Make(ctx, shop, 2); err != nil {
			t.Fatal(err)
		}
	}
	b.refuses = "/resolve"
	left, err := shop.Clean(ctx)
	if err == nil || left != len(b.open) || left == 0 {
		t.Errorf("%d left, %v; want the %d questions that the server would not close", left, err, len(b.open))
	}
}
