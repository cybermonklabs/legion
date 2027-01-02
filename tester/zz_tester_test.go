//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var ztTables = []string{"server_process_excerpts_owed_by_document", "server_process_keyword_spec_vectors",
	"server_process_rank_lock_order", "server_process_version_forms", "server_process_fence_protocols"}

func ztCount(t *testing.T, db *store.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

type ztSlow struct {
	what     string
	from, to time.Time
}

type ztLoad struct {
	mu       sync.Mutex
	statuses map[string]int
	slowest  map[string]time.Duration
	slow     []ztSlow
	phase    string
	stop     chan struct{}
	group    sync.WaitGroup
	kept     map[string][]string
}

func (l *ztLoad) enter(phase string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.phase = phase
}

func startZTLoad(t *testing.T, p *dispatchProcess, writers int, issue, document, left, right, middle, readOnly string) *ztLoad {
	t.Helper()
	l := &ztLoad{statuses: map[string]int{}, slowest: map[string]time.Duration{}, phase: "before", stop: make(chan struct{}), kept: map[string][]string{}}
	for i := range writers {
		l.group.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-l.stop:
					return
				default:
				}
				word := fmt.Sprintf("migrateload%dx%d", i, n)
				texts := map[string]string{"comment": "A comment " + word, "ask": "Is " + word + " kept?", "message": "A message " + word, "document": "Paragraph " + word}
				for _, r := range []struct{ kind, method, path, body string }{
					{"read-only", http.MethodPost, "/api/v1/issues/" + issue + "/comments", jsonBody(t, map[string]any{"body": "Under the read-only token " + word, "actor": map[string]string{"kind": "session", "id": "zt-reader"}})},
					{"title", http.MethodPatch, "/api/v1/issues/" + issue, jsonBody(t, map[string]string{"title": "Title " + word})},
					{"comment", http.MethodPost, "/api/v1/issues/" + issue + "/comments", jsonBody(t, map[string]string{"body": "A comment " + word})},
					{"ask", http.MethodPost, "/api/v1/issues/" + issue + "/asks", jsonBody(t, map[string]string{"question": "Is " + word + " kept?"})},
					{"message", http.MethodPost, "/api/v1/issues/" + issue + "/messages", jsonBody(t, map[string]string{"body": "A message " + word})},
					{"document", http.MethodPost, "/api/v1/artifacts/" + document + "/edits", paragraphEdit(t, "Paragraph "+word)},
					{"rank", http.MethodPatch, "/api/v1/issues/" + middle, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, left, right)},
				} {
					began := time.Now()
					header := asUser(dispatchTestLogin)
					if r.kind == "read-only" {
						header = http.Header{"Authorization": {"Bearer " + readOnly}}
					}
					answer, err := p.trySend(r.method, r.path, r.body, header)
					ended := time.Now()
					l.mu.Lock()
					what := l.phase + " " + r.kind
					switch {
					case err != nil:
						l.statuses[what+" error "+err.Error()]++
					case answer.status >= 300:
						l.statuses[fmt.Sprintf("%s %d %s", what, answer.status, answer.code())]++
					default:
						l.statuses[fmt.Sprintf("%s %d", what, answer.status)]++
						if text := texts[r.kind]; text != "" {
							l.kept[r.kind] = append(l.kept[r.kind], text)
							if l.phase == "during" {
								l.kept["during "+r.kind] = append(l.kept["during "+r.kind], text)
							}
						}
					}
					l.slowest[what] = max(l.slowest[what], ended.Sub(began))
					if ended.Sub(began) > 900*time.Millisecond {
						l.slow = append(l.slow, ztSlow{r.kind, began, ended})
					}
					l.mu.Unlock()
				}
			}
		})
	}
	return l
}

type ztApplied struct {
	at      time.Time
	version string
}

func ztDropQueueTriggers(t *testing.T, db *store.Pool) {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Query(ctx, `select format('drop trigger %I on %s', g.tgname, g.tgrelid::regclass)
		from pg_trigger g join pg_proc p on p.oid = g.tgfoid where p.proname like '%\_search\_term\_queue' and not g.tgisinternal order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	drops, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(drops) < 4 {
		t.Fatalf("found %d triggers that call the queue functions, want at least 4: %v", len(drops), drops)
	}
	for _, drop := range drops {
		if _, err := db.Exec(ctx, drop); err != nil {
			t.Fatalf("%s: %v", drop, err)
		}
	}
	t.Logf("before the migrate step %d triggers are gone: %v", len(drops), drops)
	if _, err := db.Exec(ctx, `delete from search_term_queue`); err != nil {
		t.Fatal(err)
	}
}

func ztHoldTheQueue(t *testing.T, db *store.Pool) func(time.Time) {
	t.Helper()
	if os.Getenv("ZZ_HOLD") == "" {
		return func(time.Time) {}
	}
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `lock table search_term_queue in row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	const before, closes = "20270102040523", "20270102040756"
	var seen, freed time.Time
	var through bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = tx.Commit(ctx) }()
		deadline := time.Now().Add(4 * time.Minute)
		for time.Now().Before(deadline) {
			var reached bool
			if err := db.QueryRow(ctx, `select exists (select 1 from schema_migrations where version::text = $1)`, before).Scan(&reached); err == nil && reached {
				seen = time.Now()
				time.Sleep(2500 * time.Millisecond)
				freed = time.Now()
				if err := db.QueryRow(ctx, `select exists (select 1 from schema_migrations where version::text = $1)`, closes).Scan(&through); err != nil {
					t.Error(err)
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	return func(began time.Time) {
		<-done
		if seen.IsZero() || through {
			t.Errorf("the held queue did not hold the migration off (reached %t, through %t), so the case proves nothing", !seen.IsZero(), through)
			return
		}
		if n := ztCount(t, db, `select count(*) from schema_migrations where version::text = '`+closes+`'`); n != 1 {
			t.Errorf("the migration that closes the queue is recorded %d times after the step, want 1", n)
		}
		t.Logf("the migration reached the held queue at +%s, the holder let go at +%s, and the step ended after it", seen.Sub(began).Round(time.Millisecond), freed.Sub(began).Round(time.Millisecond))
	}
}

func TestZTMigrateUnderLoad(t *testing.T) {
	builds := zzOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 3)
	ctx := context.Background()
	db := builds.database.Pool
	old := builds.startPrevious(t, nil)
	t.Logf("the older build is %s", builds.build.commit)
	project := uniqueProjectKey(t, "ZTML")
	old.createProject(t, project, "Writes during the migrate step")
	issue, document := old.createIssueIn(t, project, "An issue written during the migrate step", "The first text.")
	card := func(title string) string { key, _ := old.createIssueIn(t, project, title, ""); return key }
	left, right, middle := card("left"), card("right"), card("middle")
	setRankAcrossCards(t, ctx, builds.database, [][2]string{{left, "M"}, {right, "M"}, {middle, "W"}})

	untriggered := os.Getenv("ZZ_NOTRIGGERS") != ""
	if untriggered {
		ztDropQueueTriggers(t, db)
	}
	var readOnly struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(old.call(t, http.MethodPost, "/api/v1/me/agent-tokens", jsonBody(t, map[string]any{"name": "read-only under load", "scopes": []string{model.ScopeRead, model.ScopePerson}}), http.StatusCreated), &readOnly); err != nil || readOnly.Token == "" {
		t.Fatalf("mint a read-only token: %v", err)
	}
	load := startZTLoad(t, old, 4, issue, document, left, right, middle, readOnly.Token)
	time.Sleep(4 * time.Second)
	queued := ztCount(t, db, `select count(*) from search_term_queue`)
	kinds := ztCount(t, db, `select count(distinct kind) from search_term_queue`)
	t.Logf("CONTROL before the migrate step: search_term_queue holds %d rows of %d kinds", queued, kinds)
	if untriggered != (queued == 0) {
		t.Errorf("search_term_queue holds %d rows before the migration, with its triggers dropped: %t", queued, untriggered)
	}

	var applied []ztApplied
	var mu sync.Mutex
	watch := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		seen := map[string]bool{}
		first := true
		for {
			rows, err := db.Query(ctx, `select version::text from schema_migrations order by version`)
			if err == nil {
				versions, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err == nil {
					mu.Lock()
					for _, v := range versions {
						if !seen[v] {
							seen[v] = true
							if !first {
								applied = append(applied, ztApplied{time.Now(), v})
							}
						}
					}
					mu.Unlock()
					first = false
				}
			}
			select {
			case <-watch:
				return
			case <-time.After(25 * time.Millisecond):
			}
		}
	}()
	page := lanePage(t)
	began := time.Now()
	load.enter("during")
	released := ztHoldTheQueue(t, db)
	step := startLaneMigrate(t, builds.executable, builds.databaseURL(t), page, nil)
	requireLaneMigrate(t, builds.database, page, step)
	released(began)
	load.enter("after")
	t.Logf("the migrate step ran %s under load", time.Since(began).Round(time.Millisecond))
	time.Sleep(4 * time.Second)
	close(watch)
	<-watched
	close(load.stop)
	load.group.Wait()

	for what, n := range load.statuses {
		t.Logf("load: %s: %d", what, n)
		if strings.Contains(what, " read-only ") {
			if !strings.HasSuffix(what, " 403 "+contracts.DispatchReadOnlyToken) {
				t.Errorf("a comment with the read-only token was answered %s: %d times", what, n)
			}
			continue
		}
		if !strings.HasSuffix(what, " 200") && !strings.HasSuffix(what, " 201") {
			t.Errorf("during the migrate step %s: %d times", what, n)
		}
	}
	for what, took := range load.slowest {
		t.Logf("load: slowest %s: %s", what, took.Round(time.Millisecond))
		if took > 3*time.Second {
			t.Errorf("a write waited %s during the migrate step: %s", took, what)
		}
	}
	for steps := range slices.Chunk(applied, 20) {
		var line []string
		for _, a := range steps {
			line = append(line, a.version+" +"+a.at.Sub(began).Round(time.Millisecond).String())
		}
		t.Logf("applied: %s", strings.Join(line, ", "))
	}
	t.Logf("%d migrations were applied", len(applied))
	for i, s := range load.slow {
		if i == 20 {
			break
		}
		var around []string
		for _, a := range applied {
			if !a.at.Before(s.from) && !a.at.After(s.to.Add(100*time.Millisecond)) {
				around = append(around, a.version)
			}
		}
		t.Logf("slow %s %s..%s, migrations ended in it: %v", s.what, s.from.Sub(began).Round(time.Millisecond), s.to.Sub(began).Round(time.Millisecond), around)
	}

	current := builds.startCurrent(t, nil)
	for kind, query := range map[string]string{
		"comment": `select count(distinct body) from comments where issue_key = $1 and body = any($2)`,
		"ask":     `select count(distinct question) from asks where issue_key = $1 and question = any($2)`,
		"message": `select count(distinct body) from (select issue_key, body from messages union all select issue_key, body from comments) posts where issue_key = $1 and body = any($2)`,
	} {
		if kind == "message" {
			for _, table := range []string{"messages", "comments"} {
				var held int
				if err := db.QueryRow(ctx, `select count(distinct body) from `+table+` where issue_key = $1 and body = any($2)`, issue, load.kept["message"]).Scan(&held); err != nil {
					t.Fatal(err)
				}
				t.Logf("READ BACK: the table %s holds %d of the %d texts of kind message", table, held, len(load.kept["message"]))
			}
		}
		for _, when := range []string{"", "during "} {
			texts := load.kept[when+kind]
			var stored, withOneNeverSent int
			if err := db.QueryRow(ctx, query, issue, texts).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(ctx, query, issue, append(slices.Clone(texts), "never sent")).Scan(&withOneNeverSent); err != nil {
				t.Fatal(err)
			}
			if stored != len(texts) || stored == 0 || withOneNeverSent != stored {
				t.Errorf("READ BACK: the database holds %d of the %d texts of kind %s%s that were answered 201, and %d with one that was never sent", stored, len(texts), when, kind, withOneNeverSent)
			} else {
				t.Logf("READ BACK: the database holds all %d texts of kind %s%s that were answered 201", stored, when, kind)
			}
		}
	}
	for name, p := range map[string]*dispatchProcess{"the older build": old, "the new build": current} {
		text, missing := zzParagraphs(string(getJSON(t, p, "/api/v1/artifacts/"+document+"/text", nil))), 0
		for _, paragraph := range load.kept["document"] {
			if !text[paragraph] {
				missing++
			}
		}
		if missing > 0 || len(load.kept["during document"]) == 0 {
			t.Errorf("READ BACK: %s misses %d of the %d paragraphs, %d of them written during the step", name, missing, len(load.kept["document"]), len(load.kept["during document"]))
		} else {
			t.Logf("READ BACK: %s reads all %d paragraphs, %d of them written during the step", name, len(load.kept["document"]), len(load.kept["during document"]))
		}
	}
	var underReadOnly int
	if err := db.QueryRow(ctx, `select count(*) from comments where body like 'Under the read-only token%'`).Scan(&underReadOnly); err != nil || underReadOnly != 0 {
		t.Errorf("READ BACK: the database holds %d comments of the read-only token, want 0 (%v)", underReadOnly, err)
	}
	if _, err := db.Exec(ctx, `delete from search_term_queue`); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct {
		name string
		p    *dispatchProcess
	}{{"the older build", old}, {"the new build", current}} {
		word := strings.ReplaceAll(s.name, " ", "")
		s.p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": "Comment " + word}), http.StatusCreated)
		s.p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", jsonBody(t, map[string]string{"question": "Ask " + word + "?"}), http.StatusCreated)
		s.p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", jsonBody(t, map[string]string{"body": "Message " + word}), http.StatusCreated)
		s.p.call(t, http.MethodPatch, "/api/v1/issues/"+issue, jsonBody(t, map[string]string{"title": "Title " + word}), http.StatusOK)
		s.p.call(t, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", paragraphEdit(t, "Document "+word), http.StatusOK)
		s.p.createIssueIn(t, project, "An issue of "+word, "A spec of "+word)
		time.Sleep(3 * time.Second)
		if n := ztCount(t, db, `select count(*) from search_term_queue`); n != 0 {
			t.Errorf("after the migration the writes of %s left %d rows in search_term_queue, want 0", s.name, n)
		} else {
			t.Logf("after the migration the writes of %s left no row in search_term_queue", s.name)
		}
		related := s.p.call(t, http.MethodPost, "/api/v2/projects/"+project+"/related-searches", jsonBody(t, map[string]string{"text": "An issue of theolderbuild"}), http.StatusOK)
		t.Logf("%s answers the related-item check: %.200s", s.name, related)
	}
	statements := ztCount(t, db, `select count(*) from search_term_totals where project_key = $1`, project)
	t.Logf("search_term_totals holds %d rows of the project", statements)
	stop(t, current, old)
	zzMissing(t, map[string]*dispatchProcess{"the older build": old, "the new build": current})
}

func TestZTRegistryFacts(t *testing.T) {
	builds := zzOnBothSchemas(t)
	dispatchSlots.reserve(t, 4)
	ctx := context.Background()
	db := builds.database.Pool
	gitHub := githubtest.Server(t, githubtest.Spec{Handle: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"zt-installation","expires_at":"2099-01-01T00:00:00Z"}`))
		case strings.HasSuffix(r.URL.Path, "/installation"):
			_, _ = w.Write([]byte(`{"id":1}`))
		case strings.HasSuffix(r.URL.Path, "/graphql"):
			_, _ = w.Write([]byte(`{"data":{"repository":null}}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})})
	env := map[string]string{
		"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
		"DISPATCH_MERGE_WINDOW_WORKER_URL": githubtest.Server(t, githubtest.Spec{Handle: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })}),
		"DISPATCH_MERGE_BOT_MODES":         "acme/widgets=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES":   "acme/widgets=4",
	}
	maps.Copy(env, githubAppEnv(t, gitHub))
	if os.Getenv("ZZ_CONTROL") == "facts" {
		if _, err := db.Exec(ctx, `drop trigger server_process_facts_kept on server_processes`); err != nil {
			t.Fatal(err)
		}
		t.Log("CONTROL: the trigger server_process_facts_kept is gone")
	}
	all := map[string]*dispatchProcess{}
	live := func() int { return ztCount(t, db, `select count(*) from server_processes`) }
	writesCutoff := (strings.HasPrefix(builds.build.commit, "14607803") || strings.HasPrefix(builds.build.commit, "175e90fb") || strings.HasPrefix(builds.build.commit, "9e081569"))
	cutoffs := func(when string, older int) {
		t.Helper()
		want := 0
		if writesCutoff {
			want = older
		}
		held := ztCount(t, db, `select count(*) from server_process_mergeable_barriers`)
		gone := ztCount(t, db, `select count(*) from server_process_mergeable_barriers x where not exists (select from server_processes p where p.instance = x.instance)`)
		if held != want || gone != 0 {
			t.Errorf("%s server_process_mergeable_barriers holds %d rows, %d of no process; want %d and 0", when, held, gone, want)
		} else {
			t.Logf("%s server_process_mergeable_barriers holds %d rows, each of a live older process", when, held)
		}
	}
	rows := func(when string, processes int) {
		t.Helper()
		if n := live(); n != processes {
			t.Errorf("%s server_processes holds %d rows, want %d", when, n, processes)
		}
		for _, table := range ztTables {
			have := ztCount(t, db, `select count(*) from `+table)
			orphans := ztCount(t, db, `select count(*) from `+table+` x where not exists (select from server_processes p where p.instance = x.instance)`)
			if have != processes || orphans != 0 {
				t.Errorf("%s %s holds %d rows, %d of no process; want %d and 0", when, table, have, orphans, processes)
			}
		}
		t.Logf("%s each of the five fact tables and the registry hold %d rows", when, processes)
	}
	startOld := func() *dispatchProcess { return builds.startPrevious(t, env) }
	old := startOld()
	all["the first older process"] = old
	rows("with one older process", 1)
	cutoffs("with one older process", 1)
	current := builds.startCurrent(t, env)
	all["the first new process"] = current
	rows("with one process of each build", 2)
	cutoffs("with the new process started last", 1)
	older := startOld()
	all["the second older process"] = older
	rows("with two older processes and a new one", 3)
	cutoffs("with an older process started last", 2)
	stop(t, older)
	rows("once the second older process stopped", 2)
	cutoffs("once the second older process stopped", 1)
	time.Sleep(12 * time.Second)
	rows("after two heartbeats", 2)
	cutoffs("after two heartbeats", 1)
	stop(t, old)
	rows("once the first older process stopped", 1)
	cutoffs("once the first older process stopped", 0)
	stop(t, current)
	rows("once every process stopped", 0)
	cutoffs("once every process stopped", 0)
	for name, p := range all {
		for _, line := range strings.Split(p.Output.String(), "\n") {
			for _, mark := range []string{"waits for every live process to read delta rows", "writes nothing while a process of a build", "RANK_CONTENDED", "FENCE_NOT_CHECKED"} {
				if strings.Contains(line, mark) {
					t.Errorf("%s logs %q: %.300s", name, mark, line)
				}
			}
		}
	}
	zzMissing(t, all)
}

func TestZTReadRowInTheGoingTable(t *testing.T) {
	builds := zzOnBothSchemas(t)
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	db := builds.database.Pool
	old := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "ZTRT")
	current.createProject(t, project, "A read-only row in agent_tokens")
	issue, document := current.createIssueIn(t, project, "An issue a read-only token reads", "A spec to read.")
	type minted struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	mint := func(p *dispatchProcess, name string, scopes ...string) minted {
		var token minted
		body := p.call(t, http.MethodPost, "/api/v1/me/agent-tokens", jsonBody(t, map[string]any{"name": name, "scopes": scopes}), http.StatusCreated)
		if err := json.Unmarshal(body, &token); err != nil || token.Token == "" {
			t.Fatalf("decode a token: %v: %s", err, body)
		}
		return token
	}
	bearer := func(token minted) http.Header { return http.Header{"Authorization": {"Bearer " + token.Token}} }
	whereIs := func(token minted) string {
		var at string
		if err := db.QueryRow(ctx, `select coalesce((select 'agent_tokens used=' || (last_used_at is not null) || ' scopes=' || scopes::text from agent_tokens where id = $1), '')
			|| coalesce((select 'agent_read_tokens used=' || (last_used_at is not null) || ' scopes=' || scopes::text from agent_read_tokens where id = $1), '')`, token.ID).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	moved := mint(current, "a row moved into agent_tokens", model.ScopeRead, model.ScopePerson)
	kept := mint(current, "a row left in agent_read_tokens", model.ScopeRead, model.ScopePerson)
	writer := mint(current, "a token that writes", model.ScopePerson)
	oldWriter := mint(old, "a token that writes, made by the older build", model.ScopePerson)
	if _, err := db.Exec(ctx, `alter table agent_tokens drop constraint agent_tokens_scopes_check`); err != nil {
		t.Fatal(err)
	}
	var columns string
	if err := db.QueryRow(ctx, `select string_agg(quote_ident(a.column_name), ', ') from information_schema.columns a
		join information_schema.columns b on b.table_name = 'agent_read_tokens' and b.column_name = a.column_name and b.table_schema = a.table_schema
		where a.table_name = 'agent_tokens' and a.table_schema = 'public' and a.is_generated = 'NEVER'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if tag, err := db.Exec(ctx, `with gone as (delete from agent_read_tokens where id = $1 returning *) insert into agent_tokens (`+columns+`) select `+columns+` from gone`, moved.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the row: %v", err)
	}
	t.Logf("moved: %s; kept: %s; writer: %s; older build's writer: %s", whereIs(moved), whereIs(kept), whereIs(writer), whereIs(oldWriter))
	actor := map[string]string{"kind": "session", "id": "zt-reader"}
	writes := []struct{ what, method, path, body string }{
		{"a comment", http.MethodPost, "/api/v1/issues/" + issue + "/comments", jsonBody(t, map[string]any{"body": "no", "actor": actor})},
		{"a title", http.MethodPatch, "/api/v1/issues/" + issue, jsonBody(t, map[string]any{"title": "no", "actor": actor})},
		{"an ask", http.MethodPost, "/api/v1/issues/" + issue + "/asks", jsonBody(t, map[string]any{"question": "no?", "actor": actor})},
		{"a message", http.MethodPost, "/api/v1/issues/" + issue + "/messages", jsonBody(t, map[string]any{"body": "no", "actor": actor})},
		{"a document edit", http.MethodPost, "/api/v1/artifacts/" + document + "/edits", paragraphEdit(t, "no")},
		{"an issue", http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{"project": project, "title": "no", "actor": actor})},
		{"a project", http.MethodPost, "/api/v1/projects", jsonBody(t, map[string]any{"key": uniqueProjectKey(t, "NO"), "name": "no"})},
		{"a token", http.MethodPost, "/api/v1/me/agent-tokens", jsonBody(t, map[string]any{"name": "no", "scopes": []string{model.ScopePerson}})},
		{"a change of its own scopes", http.MethodPatch, "/api/v2/me/agent-tokens/" + moved.ID, jsonBody(t, map[string]any{"scopes": []string{model.ScopePerson}})},
		{"a revoke of another token", http.MethodDelete, "/api/v1/me/agent-tokens/" + writer.ID, ""},
	}
	before := ztCount(t, db, `select count(*) from events`)
	for _, token := range []struct {
		name string
		minted
	}{{"the moved token", moved}, {"the kept token", kept}} {
		for _, path := range []string{"/api/v1/issues/" + issue, "/api/v1/whoami", "/api/v1/artifacts/" + document + "/text"} {
			if answer := current.send(t, http.MethodGet, path, "", bearer(token.minted)); answer.status != http.StatusOK {
				t.Errorf("the new build answers GET %s with %s %s, want 200", path, token.name, answer)
			}
		}
		for _, w := range writes {
			answer := current.send(t, w.method, w.path, w.body, bearer(token.minted))
			t.Logf("new build, %s, %s: %d %s", token.name, w.what, answer.status, answer.code())
			if answer.status != http.StatusForbidden || answer.code() == "" {
				t.Errorf("the new build answers %s with %s %s, want 403", w.what, token.name, answer)
			}
		}
	}
	if after := ztCount(t, db, `select count(*) from events`); after != before {
		t.Errorf("the refused writes appended %d events", after-before)
	}
	control := current.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]any{"body": "yes", "actor": actor}), bearer(writer))
	t.Logf("CONTROL: the new build answers the comment with a token that writes %d", control.status)
	if control.status != http.StatusCreated {
		t.Errorf("the control token cannot write: %s", control)
	}
	if answer := old.send(t, http.MethodGet, "/api/v1/issues/"+issue, "", bearer(oldWriter)); answer.status != http.StatusOK {
		t.Errorf("the older build refuses its token: %s", answer)
	}
	testwait.Until(t, "the last use of each token in its own table", func() (string, bool) {
		for _, token := range []minted{moved, kept, writer} {
			current.send(t, http.MethodGet, "/api/v1/whoami", "", bearer(token))
		}
		m, k, w := whereIs(moved), whereIs(kept), whereIs(writer)
		return m + "; " + k + "; " + w, strings.HasPrefix(m, "agent_tokens used=true") && strings.HasPrefix(k, "agent_read_tokens used=true") && strings.HasPrefix(w, "agent_tokens used=true")
	})
	t.Logf("after use: moved %s; kept %s; writer %s", whereIs(moved), whereIs(kept), whereIs(writer))
	for _, token := range []minted{moved, kept, writer} {
		if answer := current.send(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, "", asUser(dispatchTestLogin)); answer.status >= 300 {
			t.Errorf("the new build answers the revoke of %s %s", whereIs(token), answer)
		}
	}
	time.Sleep(6 * time.Second)
	for _, token := range []minted{moved, kept, writer} {
		for name, p := range map[string]*dispatchProcess{"older": old, "new": current} {
			if answer := p.send(t, http.MethodGet, "/api/v1/whoami", "", bearer(token)); answer.status != http.StatusUnauthorized {
				t.Errorf("after the revoke the %s build answers %s", name, answer)
			}
		}
	}
}
