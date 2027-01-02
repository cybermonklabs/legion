package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestGuardsEqualScratch sends the same short transactions to a database with the guards of the newest
// migration and to one with the guards before it, and expects the same answer of both.
func TestGuardsEqualScratch(t *testing.T) {
	var before []byte
	for _, name := range []string{"20270102073000_queued_run_reads_once", "20270102073100_short_answer_guard_reads_once"} {
		down, err := os.ReadFile("migrations/" + name + ".down.sql")
		if err != nil {
			t.Fatal(err)
		}
		before = append(before, down...)
	}
	run, other, added, request := "'"+factsRun+"'", factsOther, "'"+factsNewRun+"'", "'"+factsRequest+"'"
	const event = `(random() * 1e15)::bigint`
	fact := func(from, to, kind, asserted, seq string) string {
		columns, values := "", ""
		if seq != "" {
			columns, values = "seq, ", seq+", "
		}
		return `insert into graph_tuples (` + columns + `from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) overriding system value values (` + values +
			`'interaction', ` + from + `, 'conversation', '` + kind + `', '` + to + `', '` + factsAskedAt + `', '{}', ` + event + `, ` + asserted + `)`
	}
	row := func(author, at, conversation string) string {
		return `insert into going_runs (id, author_login, words, created_at, conversation_id) values (` + added + `, ` + author + `, 'w', ` + at + `, ` + conversation + `)`
	}
	alice, at := `'alice@example.com'`, `'`+factsAskedAt+`'`
	node := func(change, id string) string {
		return `update graph_nodes set ` + change + ` where kind = 'interaction' and id = ` + id
	}
	set := func(change, id string) string { return `update going_runs set ` + change + ` where id = ` + id }
	facts := ` where from_kind = 'interaction' and kind = 'conversation' and from_id = `
	steps := []string{
		row(alice, at, added), row(alice, at, "'"+other+"'"), row("null", "null", "null"), row(alice, "null", "null"), row("null", "null", "'"+other+"'"), row(alice, at, "null"), row("'bob@example.com'", at, added), row(alice, "now()", added),
		set(`conversation_id = '`+other+`'`, run), set(`conversation_id = `+run, run), set(`conversation_id = null`, run), set(`author_login = 'bob@example.com'`, run), set(`author_login = `+alice, run),
		set(`created_at = now()`, run), set(`created_at = `+at, run), set(`words = 'x'`, run), set(`state = 'stopped'`, run), set(`id = `+added, run), set(`conversation_id = '`+other+`'`, added), set(`conversation_id = `+added, added),
		`delete from going_runs where id = ` + run, `delete from going_runs where id = ` + added,
		strings.TrimSuffix(runNodeAloneSQL(factsNewRun, factsNewRun), ";"), strings.TrimSuffix(runNodeAloneSQL(factsNewRun, factsOther), ";"), strings.TrimSuffix(runNodeAloneSQL(factsNewRun, "word"), ";"),
		node(`attributes = attributes || '{"conversation":"`+other+`"}'`, run), node(`attributes = attributes || '{"conversation":"`+factsRun+`"}'`, run), node(`attributes = attributes - 'conversation'`, run),
		node(`made_by = '{"kind":"user","id":"bob@example.com"}'`, run), node(`made_by = '{"kind":"user","id":"alice@example.com"}'`, run), node(`made_by = '{"kind":"session","id":"alice@example.com"}'`, run),
		node(`made_at = now()`, run), node(`made_at = `+at, run), node(`state = 'gone'`, run), node(`attributes = attributes || '{"source":"going_requests"}'`, run),
		node(`attributes = attributes || '{"source":"going_runs"}'`, run), node(`id = `+added, run), node(`kind = 'x'`, run),
		`delete from graph_nodes where kind = 'interaction' and id = ` + run, `delete from graph_nodes where kind = 'interaction' and id = ` + added,
		fact(run, factsRun, "value", "true", ""), fact(run, other, "value", "true", ""), fact(run, factsRun, "value", "false", ""), fact(run, other, "value", "false", ""),
		fact(added, factsNewRun, "value", "true", ""), fact(added, other, "value", "true", ""), fact(run, other, "person", "true", ""), fact(run, factsRun, "person", "true", ""),
		fact(run, other, "value", "true", `(select min(seq) - 1 from graph_tuples)`), fact(run, factsRun, "value", "false", `(select min(seq) - 1 from graph_tuples)`),
		fact(run, "word", "value", "true", ""), fact("'word'", other, "value", "true", ""), fact(run, strings.ToUpper(factsNewRun), "value", "true", ""),
		`update graph_tuples set to_id = '` + other + `'` + facts + run, `update graph_tuples set asserted = false` + facts + run, `update graph_tuples set from_id = ` + added + facts + run,
		`update graph_tuples set seq = (select max(seq) + 1 from graph_tuples)` + facts + run + ` and to_id = '` + other + `' and seq = (select min(seq) from graph_tuples` + facts + run + `)`,
		`update graph_tuples set to_kind = 'person'` + facts + run, `delete from graph_tuples` + facts + run, `delete from graph_tuples` + facts + added,
		fact(request, factsRequest, "value", "true", ""), fact(request, other, "value", "true", ""),
		`insert into going_runs (id, author_login, words, created_at, conversation_id) values (` + request + `, 'alice@example.com', 'w', ` + at + `, ` + request + `)`,
		`update going_requests set author = '{"kind":"user","id":"bob@example.com"}'`, `delete from going_requests`,
	}
	newRequest := "'" + factsNewRequest + "'"
	asked := func(author, project string) string {
		return `insert into going_requests (id, author, project, words, ends_at) values (` + newRequest + `, ` + author + `, ` + project + `, 'w', now())`
	}
	answers := func(change, id string) string { return `update going_requests set ` + change + ` where id = ` + id }
	bob, asker := `'{"kind":"user","id":"bob@example.com"}'`, `'`+factsAsker+`'`
	asks := strings.TrimSuffix(requestNodeSQL(factsNewRequest), ";")
	if os.Getenv("EQUAL_ITEMS") == "requests" {
		steps = []string{
			asked(asker, "'BAR'"), asked("null", "null"), asked(asker, "null"), asked(bob, "'BAR'"), asked(asker, "'FOO'"), asked(asker, "''"), asked("'{}'", "''"),
			answers(`author = `+bob, request), answers(`author = `+asker, request), answers(`author = null`, request), answers(`project = 'FOO'`, request), answers(`project = 'BAR'`, request), answers(`project = null`, request),
			answers(`id = `+newRequest, request), answers(`words = 'x'`, request), answers(`author = `+bob, newRequest), answers(`author = `+asker, newRequest), answers(`project = 'FOO'`, newRequest), answers(`project = 'BAR'`, newRequest),
			`delete from going_requests where id = ` + request, `delete from going_requests where id = ` + newRequest,
			asks, strings.Replace(asks, `'BAR'`, `null`, 1), strings.Replace(asks, `going_requests`, `going_runs`, 1),
			node(`made_by = `+bob, request), node(`made_by = `+asker, request), node(`project_key = 'FOO'`, request), node(`project_key = 'BAR'`, request), node(`project_key = null`, request),
			node(`made_by = `+bob, newRequest), node(`project_key = 'FOO'`, newRequest), node(`state = 'gone'`, request), node(`made_at = now()`, request),
			node(`attributes = attributes || '{"source":"going_runs"}'`, request), node(`attributes = attributes || '{"source":"going_requests"}'`, request), node(`attributes = attributes - 'source'`, newRequest),
			node(`id = `+newRequest, request), node(`kind = 'x'`, request), `update graph_nodes set kind = 'interaction' where id = ` + request,
			`delete from graph_nodes where kind = 'interaction' and id = ` + request, `delete from graph_nodes where kind = 'interaction' and id = ` + newRequest,
			fact(request, factsRequest, "value", "true", ""), fact(newRequest, factsNewRequest, "value", "true", ""), fact(request, factsRequest, "value", "false", ""), `delete from graph_tuples` + facts + request,
			`insert into going_runs (id, author_login, words, created_at, conversation_id) values (` + request + `, 'alice@example.com', 'w', ` + at + `, ` + request + `)`, `delete from going_runs where id = ` + request,
		}
	}
	seed := requestNodeSQL(factsRequest) + factsRequestRow + conversationFactSQL(factsRun, factsOther) + runNodeSQL(factsRun, factsRun) + factsRunRow
	again := `rollback; set session_replication_role = replica; delete from going_requests; delete from going_runs; delete from graph_tuples where from_kind = 'interaction';
		delete from graph_nodes where kind in ('interaction', 'x'); set session_replication_role = origin; ` + seed
	const clean = `vacuum graph_nodes, graph_tuples, going_runs, going_requests`
	answer := func(err error) string {
		if err == nil {
			return "stands"
		}
		refused := ReadSQLState(err).PgError()
		if refused == nil {
			return err.Error()
		}
		return refused.Code + " " + refused.ConstraintName
	}
	type work struct {
		name  string
		first string
		then  string
	}
	jobs := make(chan work, 1024)
	var mu sync.Mutex
	counts, differ := map[string]int{}, 0
	report := func(kind, name, whole, kept string) {
		mu.Lock()
		defer mu.Unlock()
		counts[kind+": "+whole]++
		if whole != kept {
			counts[kind+": DIFFERS, before "+whole+", now "+kept]++
			if differ++; differ <= 30 {
				t.Errorf("%s: before %s, now %s:\n%s", kind, whole, kept, name)
			}
		}
	}
	var workers sync.WaitGroup
	for range 8 {
		databases := [2]*Store{openTestStore(t), openTestStore(t)}
		if _, err := databases[0].Pool.Exec(t.Context(), string(before)); err != nil {
			t.Fatal(err)
		}
		var ones, twos [2]*pgconn.PgConn
		for i, database := range databases {
			seedCommandBar(t, database)
			for _, conns := range []*[2]*pgconn.PgConn{&ones, &twos} {
				conn, err := database.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(conn.Release)
				conns[i] = conn.Conn().PgConn()
			}
			if _, err := ones[i].Exec(t.Context(), "set synchronous_commit = off").ReadAll(); err != nil {
				t.Fatal(err)
			}
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			ctx := context.WithoutCancel(t.Context())
			send := func(conn *pgconn.PgConn, sql string) error { _, err := conn.Exec(ctx, sql).ReadAll(); return err }
			done := 0
			for job := range jobs {
				var got [2]string
				for i := range databases {
					if done%400 == 0 {
						if err := send(ones[i], clean); err != nil {
							t.Errorf("vacuum: %v", err)
						}
					}
					if job.then == "" {
						got[i] = answer(send(ones[i], job.first))
						_ = send(ones[i], "rollback")
						continue
					}
					if err := send(ones[i], "begin; "+job.first); err != nil {
						got[i] = "first: " + answer(err)
					} else if err := send(twos[i], "begin; set local lock_timeout = '40ms'; "+job.then); err != nil {
						got[i] = "second: " + answer(err)
					} else {
						first := answer(send(ones[i], "set constraints all immediate"))
						if first == "stands" {
							first = answer(send(ones[i], "commit"))
						}
						if first != "stands" {
							_ = send(ones[i], "rollback")
						}
						got[i] = first + ", then " + answer(send(twos[i], "set constraints all immediate"))
					}
					_ = send(twos[i], "rollback")
					if err := send(ones[i], again); err != nil {
						t.Errorf("seed again: %v", err)
					}
				}
				done++
				kind := "one transaction"
				if job.then != "" {
					kind = "two transactions"
				}
				report(kind, job.name, got[0], got[1])
			}
		}()
	}
	const all = "; set constraints all immediate; "
	for i, a := range steps {
		jobs <- work{a, "begin; " + a + all, ""}
		for j, b := range steps {
			jobs <- work{a + "\n" + b, "begin; " + a + "; " + b + all, ""}
			jobs <- work{a + "\nCHECKED\n" + b, "begin; set constraints all immediate; " + a + "; " + b + all, ""}
			jobs <- work{"FIRST " + a + "\nSECOND " + b, a, b}
			for k, c := range steps {
				if i == j || j == k {
					continue
				}
				jobs <- work{a + "\n" + b + "\n" + c, "begin; " + a + "; " + b + "; " + c + all, ""}
				jobs <- work{a + "\n" + b + "\nCHECKED\n" + c, "begin; " + a + "; " + b + all + "set constraints all deferred; " + c + all, ""}
			}
		}
	}
	close(jobs)
	workers.Wait()
	for kind, count := range counts {
		fmt.Printf("EQUAL|%d|%s\n", count, kind)
	}
	fmt.Printf("EQUAL|%d|steps\nEQUAL|%d|differences\n", len(steps), differ)
}
