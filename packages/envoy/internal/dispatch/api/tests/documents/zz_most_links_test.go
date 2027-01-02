//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"

	"github.com/jackc/pgx/v5"
)

const zzLetters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func zzKeys(save int) string {
	var line []string
	for _, letter := range zzLetters[26:48] {
		for number := 1; number <= 9; number++ {
			line = append(line, fmt.Sprintf("%c%c-%d", "KL"[save], letter, number))
		}
	}
	return strings.Join(line[:195], " ")
}

var zzArms = []string{"both ways", "without"}

func TestZZLargestWrites(t *testing.T) {
	times := map[string][]float64{}
	rounds := 3
	if at, err := strconv.Atoi(os.Getenv("ZZ_ROUNDS")); err == nil {
		rounds = at
	}
	orders := [][]string{{"both ways", "without"}, {"without", "both ways"}}
	first, _ := strconv.Atoi(os.Getenv("ZZ_FIRST"))
	for round := 0; round < rounds; round++ {
		for _, arm := range orders[(first+round)%2] {
			t.Run(strconv.Itoa(round+1)+arm, func(t *testing.T) { zzWrites(t, round+1, arm, times) })
		}
	}
	for _, write := range zzKinds {
		for _, arm := range zzArms {
			if len(times[write+arm]) == 0 {
				break
			}
			t.Logf("WRITES %s, %s: %.2f", write, arm, times[write+arm])
		}
		for _, arm := range zzArms[:1] {
			if len(times[write+arm]) == 0 {
				break
			}
			sum := 0.0
			for n := range times[write+arm] {
				sum += times[write+arm][n] - times[write+"without"][n]
			}
			t.Logf("WRITES %s, %s longer than without by: mean %.2f", write, arm, sum/float64(len(times[write+arm])))
		}
	}
}

var zzKinds = []string{"a new issue with its spec", "a new comment", "an edit of every link of a comment", "upload of a document", "longest wait for the pass after it", "upload with every link replaced", "longest wait for the pass after that",
	"upload of a document of requirements", "longest wait for the pass after it (requirements)", "upload of requirements with every link replaced", "longest wait for the pass after that (requirements)"}

func zzMiddle(values []float64, at float64) float64 {
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return sorted[int(at*float64(len(sorted)-1))]
}

func TestZZSmallSaves(t *testing.T) {
	blocks := 15
	if at, err := strconv.Atoi(os.Getenv("ZZ_BLOCKS")); err == nil {
		blocks = at
	}
	s := zzServe(t)
	document := func(changed, turn int) string {
		var b strings.Builder
		for n := 0; n < 100; n++ {
			number := 1 + n
			if n < changed {
				number = 101 + n + 50*(turn%2)
			}
			b.WriteString(fmt.Sprintf("Paragraph %d says why KA-%d matters here.\n\n", n, number))
		}
		return b.String()
	}
	s.run(`insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'KA-' || n, 'KA', n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0') from generate_series(1, 200) n`)
	s.upload(document(0, 0))
	s.settled(2 * time.Second)
	saves := map[string][]float64{}
	wrong := 0
	for block := 0; block < blocks; block++ {
		arm := zzArms[(block+block/2)%2]
		s.set(arm)
		for _, changed := range []int{1, 50} {
			for turn := 0; turn < 14; turn++ {
				took := s.upload(document(changed, turn))
				if turn >= 2 {
					saves[fmt.Sprintf("%d %s", changed, arm)] = append(saves[fmt.Sprintf("%d %s", changed, arm)], float64(took.Microseconds())/1000)
				}
			}
			if arm != "without" {
				wrong += s.count(`select count(*) from block_refs b full join (select * from text_links where from_kind = 'artifact' and block_id <> '') l
					on l.from_id::text = b.artifact_id::text and l.block_id = b.block_id and l.kind = b.kind and l.to_kind = b.to_kind and l.to_id = b.to_id
					where b.artifact_id is null or l.from_id is null`)
			}
		}
	}
	for _, changed := range []int{1, 50} {
		for _, arm := range zzArms {
			v := saves[fmt.Sprintf("%d %s", changed, arm)]
			t.Logf("SMALL %d of 100 links changed, %s: median %.1f ms, middle half %.1f to %.1f, %d saves", changed, arm, zzMiddle(v, 0.5), zzMiddle(v, 0.25), zzMiddle(v, 0.75), len(v))
		}
	}
	t.Logf("SMALL rows that differ between block_refs and text_links after the saves with triggers: %d; text_links %d, marks %d", wrong, s.count(`select count(*) from text_links`), s.count(`select count(*) from table_copy_open`))
}

type zzServer struct {
	t        *testing.T
	handler  http.Handler
	run      func(string)
	count    func(string) int
	settled  func(time.Duration)
	upload   func(string) time.Duration
	set      func(string)
	pass     func() (wait, took float64, passes int)
	document *string
	pool     *store.Pool
}

func zzServe(t *testing.T) zzServer {
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	apitest.CreateDuplicateTestProject(t, handler, "KA")
	run := func(script string) {
		if err := storetest.RunScript(t.Context(), database.Pool, script); err != nil {
			t.Fatal(err)
		}
	}
	count := func(query string) (n int) {
		if err := database.Pool.QueryRow(t.Context(), query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	settled := func(quiet time.Duration) {
		began, busy := time.Now(), time.Now()
		for time.Since(busy) < quiet {
			if count(`select (select count(*) from doc_settlements_pending) + (select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and xact_start is not null)`) > 0 {
				busy = time.Now()
			}
			if time.Since(began) > 10*time.Minute {
				t.Fatal("the document did not settle in ten minutes")
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	document := "links.md"
	upload := func(markdown string) time.Duration {
		owner, fields := "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": document}
		if base := apitest.UploadBaseNamed(t, handler, owner, document); base != nil {
			fields["precondition"] = apitest.EncodeUploadBase(t, base)
		}
		began := time.Now()
		response := apitest.MultipartRequest(t, handler, owner, fields, document, "text/markdown", []byte(markdown), "alice")
		took := time.Since(began)
		if response.Code != http.StatusCreated {
			t.Fatalf("status %d after %s: %.300s", response.Code, took, response.Body.String())
		}
		return took
	}
	for _, setting := range []string{"session_preload_libraries = 'auto_explain'", "auto_explain.log_min_duration = 2000", "auto_explain.log_nested_statements = on",
		"auto_explain.log_analyze = on", "auto_explain.log_timing = off", "auto_explain.log_parameter_max_length = 200"} {
		if _, err := database.Pool.Exec(t.Context(), `do $set$ begin execute format('alter database %I set `+strings.ReplaceAll(setting, "'", "''")+`', current_database()); end $set$`); err != nil {
			t.Logf("LARGEST runs without %s: %v", setting, err)
		}
	}
	refused := false
	set := func(arm string) {
		mode := "disable"
		if arm == "both ways" {
			mode = "enable always"
		}
		run(`alter table text_links ` + mode + ` trigger text_links_back_insert, ` + mode + ` trigger text_links_back_update, ` + mode + ` trigger text_links_back_delete`)
		run(`delete from public.table_copy_open where copy = 'text_links'`)
		if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) graph_tuples, refs, block_refs, comment_block_refs, text_links`); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `checkpoint`); err != nil && !refused {
			refused = true
			t.Logf("LARGEST runs without checkpoints: %v", err)
		}
		database.Pool.Reset()
	}
	pass := func() (wait, took float64, passes int) {
		owed := func() int {
			return count(`select count(*) from document_block_versions b join artifacts a on a.id = b.artifact_id where a.name = '` + document + `' and b.version is null`)
		}
		done, waits := make(chan struct{}), make(chan float64)
		go func() {
			longest := 0.0
			for {
				select {
				case <-done:
					waits <- longest
					return
				case <-time.After(5 * time.Millisecond):
				}
				tx, err := database.Pool.Begin(context.Background())
				if err != nil {
					t.Error(err)
					continue
				}
				began := time.Now()
				if err := store.LockOwner(context.Background(), tx, store.IssueOwner(issue.Key)); err != nil {
					t.Error(err)
				}
				longest = max(longest, time.Since(began).Seconds())
				_ = tx.Rollback(context.Background())
			}
		}()
		began := time.Now()
		for ; owed() > 0 && passes < 40; passes++ {
			testserver.ReconcileBlockIndexPass(t, deps)
		}
		took = time.Since(began).Seconds()
		close(done)
		return <-waits, took, passes
	}
	return zzServer{t: t, document: &document, pass: pass, handler: handler, run: run, count: count, settled: settled, upload: upload, set: set, pool: database.Pool}
}

func zzWrites(t *testing.T, round int, arm string, times map[string][]float64) {
	most := 1<<20 - 1500
	if at, err := strconv.Atoi(os.Getenv("ZZ_BYTES")); err == nil {
		most = at
	}
	s := zzServe(t)
	s.run(`insert into projects (key, name, default_assignee) select key_of, key_of || ' project', default_assignee
		from projects, (select a || chr(64 + n) key_of from unnest(array['K', 'L']) a, generate_series(1, 22) n) k where key = 'KA' and key_of <> 'KA'`)
	s.run(`insert into issues (key, project_key, number, title, status, created_by, rank)
		select p.key || '-' || n, p.key, n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0') from projects p, generate_series(1, 9) n where p.key ~ '^[KL][A-V]$'`)
	apitest.CreateDuplicateTestProject(t, s.handler, "ZZ")
	body := func(save int, typed bool) string {
		var b strings.Builder
		for line, n := zzKeys(save), 0; b.Len()+b.Len()/len(line)*2+len(line)+40 <= most; n++ {
			if typed {
				b.WriteString(fmt.Sprintf(":::requirement{#r%d}\n%s\n:::\n\n", n, line))
			} else {
				b.WriteString(line + "\n\n")
			}
		}
		return b.String()
	}
	send := func(method, path string, fields map[string]any) (id string, took float64) {
		began := time.Now()
		response := apitest.DispatchRequest(t, s.handler, method, path, fields, "alice")
		took = time.Since(began).Seconds()
		if response.Code >= 300 {
			t.Fatalf("%s %s: status %d after %.1f s: %.300s", method, path, response.Code, took, response.Body.String())
		}
		var answer struct{ ID, Key string }
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Key != "" {
			return answer.Key, took
		}
		return answer.ID, took
	}
	first, second := body(0, false), body(1, false)
	issue, _ := send(http.MethodPost, "/api/v1/issues", map[string]any{"project": "ZZ", "title": "Warm up", "spec": "Short.", "force": true})
	s.settled(2 * time.Second)
	quiet := 6 * time.Second
	if at, err := strconv.Atoi(os.Getenv("ZZ_QUIET")); err == nil {
		quiet = time.Duration(at) * time.Second
	}
	s.set(arm)
	line := ""
	note := func(kind int, took float64) {
		times[zzKinds[kind]+arm] = append(times[zzKinds[kind]+arm], took)
		line += fmt.Sprintf(" %.2f", took)
		t.Logf("LARGEST %s, %s: %.2f s", zzKinds[kind], arm, took)
	}
	if os.Getenv("ZZ_PASS_ONLY") == "" {
		_, took := send(http.MethodPost, "/api/v1/issues", map[string]any{"project": "ZZ", "title": "Links", "spec": first, "force": true})
		note(0, took)
		s.settled(quiet)
		line += fmt.Sprintf(" (%d rows)", s.count(`select count(*) from text_links`))
		comment, took := send(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": first})
		note(1, took)
		s.settled(quiet)
		_, took = send(http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": second})
		note(2, took)
		s.settled(quiet)
		line += fmt.Sprintf(" (%d rows)", s.count(`select count(*) from text_links where from_id = '`+comment+`'`))
	}
	for n, text := range []string{first, second, body(0, true), body(1, true)} {
		if only := os.Getenv("ZZ_PASS_ONLY"); only == "typed" && n < 2 || only == "plain" && n > 1 || os.Getenv("ZZ_PASS_ONLY") == "" && os.Getenv("ZZ_SAVES_ONLY") != "" {
			continue
		}
		*s.document = []string{"links.md", "typed.md"}[n/2]
		note(3+2*n, s.upload(text).Seconds())
		s.settled(quiet)
		wait, took, passes := s.pass()
		note(4+2*n, wait)
		line += fmt.Sprintf(" (the pass took %.1f s in %d runs; of %d rows one transaction wrote %d)", took, passes,
			s.count(`select count(*) from text_links b join artifacts a on a.id = b.from_id where a.name = '`+*s.document+`'`),
			s.count(`select coalesce(max(n), 0) from (select count(*) n from text_links b join artifacts a on a.id = b.from_id where a.name = '`+*s.document+`' group by b.xmin::text) x`))
		s.settled(quiet)
	}
	t.Logf("WRITES round %d %s:%s, marks %d", round, arm, line, s.count(`select count(*) from table_copy_open`))
}

type zzLongest struct {
	stop chan struct{}
	done chan string
}

func zzWatch(t *testing.T, s zzServer, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) zzLongest {
	w := zzLongest{make(chan struct{}), make(chan string, 1)}
	go func() {
		longest, statement, bound := 0.0, "", ""
		for {
			select {
			case <-w.stop:
				w.done <- fmt.Sprintf("longest statement %.2f s (%s), statement_timeout %s", longest, statement, bound)
				return
			case <-time.After(25 * time.Millisecond):
			}
			var took float64
			var text, timeout string
			err := pool.QueryRow(context.Background(), `select extract(epoch from clock_timestamp() - a.query_start)::float8, left(regexp_replace(a.query, '\s+', ' ', 'g'), 2000), current_setting('statement_timeout')
				from pg_stat_activity a where a.datname = current_database() and a.pid <> pg_backend_pid() and a.state = 'active' order by a.query_start limit 1`).Scan(&took, &text, &timeout)
			if err == nil && took > longest {
				verb := "other"
				for _, each := range []string{"insert into text_links", "delete from text_links", "update text_links", "insert into graph_tuples", "insert into comment_block_texts", "insert into graph_nodes", "insert into document_blocks"} {
					if strings.Contains(text, each) {
						verb = each
					}
				}
				longest, statement, bound = took, verb+": "+text[:min(len(text), 70)], timeout
			}
		}
	}()
	return w
}

func (w zzLongest) end() string {
	close(w.stop)
	return <-w.done
}

func TestZZSizes(t *testing.T) {
	s := zzServe(t)
	s.run(`insert into projects (key, name, default_assignee) select key_of, key_of || ' project', default_assignee
		from projects, (select a || chr(64 + n) key_of from unnest(array['K', 'L']) a, generate_series(1, 22) n) k where key = 'KA' and key_of <> 'KA'`)
	s.run(`insert into issues (key, project_key, number, title, status, created_by, rank)
		select p.key || '-' || n, p.key, n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0') from projects p, generate_series(1, 9) n where p.key ~ '^[KL][A-V]$'`)
	apitest.CreateDuplicateTestProject(t, s.handler, "ZZ")
	body := func(save, links int) string {
		line := strings.Fields(zzKeys(save))
		var b strings.Builder
		for left := links; left > 0; left -= len(line) {
			b.WriteString(strings.Join(line[:min(left, len(line))], " ") + "\n\n")
		}
		return b.String()
	}
	send := func(method, path string, fields map[string]any) (string, float64) {
		began := time.Now()
		response := apitest.DispatchRequest(t, s.handler, method, path, fields, "alice")
		took := time.Since(began).Seconds()
		if response.Code >= 300 {
			t.Errorf("LARGEST %s %s: status %d after %.1f s: %.400s", method, path, response.Code, took, response.Body.String())
			return "", took
		}
		var answer struct{ ID, Key string }
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Key != "" {
			return answer.Key, took
		}
		return answer.ID, took
	}
	issue, _ := send(http.MethodPost, "/api/v1/issues", map[string]any{"project": "ZZ", "title": "Warm up", "spec": "Short.", "force": true})
	s.settled(2 * time.Second)
	one := func(arm, what string, links int, save func() (string, float64)) string {
		watch := zzWatch(t, s, s.pool)
		id, took := save()
		t.Logf("LARGEST %s with %d links, %s: %.2f s; %s", what, links, arm, took, watch.end())
		s.settled(3 * time.Second)
		return id
	}
	sizes := func(arm string, ofIssue, ofComment int) {
		s.set(arm)
		one(arm, "a new issue", ofIssue, func() (string, float64) {
			return send(http.MethodPost, "/api/v1/issues", map[string]any{"project": "ZZ", "title": "Links", "spec": body(0, ofIssue), "force": true})
		})
		comment := one(arm, "a new comment", ofComment, func() (string, float64) {
			return send(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body(0, ofComment)})
		})
		if comment != "" {
			one(arm, "every link of a comment edited", ofComment, func() (string, float64) {
				return send(http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": body(1, ofComment)})
			})
		}
	}
	for round := 0; round < 3; round++ {
		for n := range zzArms {
			sizes(zzArms[(n+round)%2], 7500, 1600)
		}
	}
	for round := 0; round < 2; round++ {
		sizes("both ways", 208650, 208650)
	}
}
