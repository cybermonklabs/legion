package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	warmTexts   = 64
	warmAtOnce  = 4
	warmUpsMost = 4
	settle      = 30 * time.Millisecond
	quiet       = 150 * time.Millisecond
	statsWait   = 11500 * time.Millisecond
)

type taken struct {
	*search
	form     string
	slot     int
	answer   answer
	database time.Duration
	server   time.Duration
	idle     float64
}

func warmText(searches []*search, n int) string {
	word := func(at int) string {
		words := strings.Fields(strings.ReplaceAll(searches[at%len(searches)].Q, `"`, ""))
		return words[len(words)-1]
	}
	return word(n) + " " + word(7*n+3) + " " + word(11*n+5)
}

func proveForms(ctx context.Context, db *database, server *server, searches []*search) error {
	var sent []*search
	for _, scope := range []string{"one", "all"} {
		for n := range 3 {
			one := &search{text: warmText(searches, n), Narrow: "none"}
			if scope == "one" {
				one.project = db.projects[0].key
			}
			sent = append(sent, one)
		}
	}
	for _, form := range forms {
		before, err := db.indexReads(ctx)
		if err != nil {
			return err
		}
		var ids []string
		for _, one := range sent {
			got := server.search(ctx, one, form)
			if got.status != 200 {
				return refuse(exitServer, "a first search in the form %s got status %d", form, got.status)
			}
			ids = append(ids, got.id)
		}
		if err := sleep(ctx, statsWait); err != nil {
			return err
		}
		after, err := db.indexReads(ctx)
		if err != nil {
			return err
		}
		records, err := db.readRecords(ctx, server.mark)
		if err != nil {
			return err
		}
		withVectors := 0
		for _, id := range ids {
			if one := records[id]; one != nil && strings.Contains(one.Shape, "vectors") {
				withVectors++
			}
		}
		read := func(names ...string) (n int64) {
			for _, name := range names {
				n += after[name] - before[name]
			}
			return n
		}
		first, more := read("meaning_vectors issue", "meaning_vectors ask"), read("meaning_vectors document", "meaning_vectors comment", "meaning_vectors message")
		say("proof, form %s, %d searches: walks of embeddings' graphs: issue %d, ask %d; of meaning_vectors' graphs: issue %d, ask %d, document %d, comment %d, message %d; %d records name the vectors", form, len(sent),
			read("embeddings_cosine_issue"), read("embeddings_cosine_ask_part"), read("meaning_vectors issue"), read("meaning_vectors ask"), read("meaning_vectors document"), read("meaning_vectors comment"), read("meaning_vectors message"), withVectors)
		switch {
		case form == "off" && first+more+int64(withVectors) > 0:
			return refuse(exitForms, "the form off read meaning_vectors, so something else searches this database or the server's own setting is not off")
		case form != "off" && (first == 0 || withVectors < len(sent)):
			return refuse(exitForms, "the form %s did not read the graphs of issues and questions: the server does not take the header Dispatch-Meaning-Vector-Arms, or the graphs are cold", form)
		case form == "on" && more > 0:
			return refuse(exitForms, "the form on read the graphs of documents or comments too: the server is from before the forms on and all were told apart")
		case form == "all" && more == 0:
			return refuse(exitForms, "the form all did not read the graphs of documents and comments: the server is from before the forms on and all were told apart, or the graphs are cold")
		}
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

const poolSQL = ` from pg_stat_activity where datname = current_database() and backend_type = 'client backend'
	and application_name like '` + poolName + `%' and application_name not like '` + watchName + `%' and application_name not like '%/%'`

type warmth struct {
	mu     sync.Mutex
	served map[string]map[int]bool
	failed error
	sent   int
}

func newWarmth() *warmth {
	return &warmth{served: map[string]map[int]bool{"off": {}, "on": {}, "all": {}}}
}

func (w *warmth) watch(ctx context.Context, conn *pgx.Conn) {
	for ctx.Err() == nil {
		rows, err := conn.Query(ctx, `select pid, left(query, 1000)`+poolSQL)
		if err == nil {
			var pid int
			var text string
			_, err = pgx.ForEachRow(rows, []any{&pid, &text}, func() error {
				w.mu.Lock()
				defer w.mu.Unlock()
				if form := formOf(text); form != "" {
					w.served[form][pid] = true
				}
				return nil
			})
		}
		if err != nil && ctx.Err() == nil {
			w.mu.Lock()
			w.failed = err
			w.mu.Unlock()
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func formOf(statement string) string {
	marker, _, marked := strings.Cut(strings.TrimPrefix(statement, "/* meaning "), " */")
	switch {
	case marked && strings.HasPrefix(statement, "/* meaning ") && (strings.HasSuffix(marker, " document") || strings.HasSuffix(marker, " comment")):
		return "all"
	case marked && strings.HasPrefix(statement, "/* meaning "):
		return "on"
	case strings.Contains(statement, "websearch_to_tsquery") && strings.Contains(statement, "meaning_issue"):
		return "off"
	}
	return ""
}

func (db *database) pool(ctx context.Context) (map[int]bool, error) {
	rows, err := db.conn.Query(ctx, `select pid`+poolSQL)
	if err != nil {
		return nil, err
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[int])
	open := map[int]bool{}
	for _, pid := range pids {
		open[pid] = true
	}
	return open, err
}

func warmUp(ctx context.Context, s settings, db *database, server *server, searches []*search, w *warmth, most time.Duration) (map[int]bool, error) {
	conn, err := pgx.ConnectConfig(ctx, db.conn.Config().Copy())
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	watching, stop := context.WithCancel(ctx)
	var watcher sync.WaitGroup
	watcher.Go(func() { w.watch(watching, conn) })
	defer func() { stop(); watcher.Wait() }()

	began, sent, failed := time.Now(), map[string]int{}, 0
	burst := func(form string) {
		var all sync.WaitGroup
		answers := make([]answer, warmAtOnce)
		for at := range answers {
			one := &search{text: warmText(searches, w.sent%warmTexts), Narrow: "none"}
			w.sent++
			all.Go(func() { answers[at] = server.search(ctx, one, form) })
		}
		all.Wait()
		sent[form] += len(answers)
		for _, got := range answers {
			if got.status != 200 {
				failed++
			}
		}
	}
	for round := 1; ; round++ {
		for _, form := range []string{"all", "on", "all", "off"} {
			burst(form)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		open, err := db.pool(ctx)
		if err != nil {
			return nil, err
		}
		w.mu.Lock()
		served, every, broken := "", true, w.failed
		for _, form := range forms {
			of := 0
			for pid := range open {
				if w.served[form][pid] {
					of++
				}
			}
			served += fmt.Sprintf(", %s %d of %d", form, of, s.searchPool())
			every = every && of >= s.searchPool()
		}
		w.mu.Unlock()
		if broken != nil {
			return nil, broken
		}
		late := time.Since(began) > most
		if every && round >= 5 || late {
			say("warm-up: %d uncounted searches over every project (off %d, on %d, all %d; %d without an answer) in %d rounds, %s", sent["off"]+sent["on"]+sent["all"], sent["off"], sent["on"], sent["all"], failed, round, time.Since(began).Round(time.Second))
			say("warm-up: connections of the pool that served each form%s", served)
			if !every {
				say("WARNING: the warm-up reached its longest time before every connection had served every form; the slowest answers may be first uses of a connection")
			}
			return open, nil
		}
		if round%10 == 0 {
			say("warm-up, round %d%s", round, served)
		}
	}
}

func count(ctx context.Context, s settings, db *database, server *server, searches []*search, w *warmth, known map[int]bool) error {
	file, err := os.Create(filepath.Join(s.out, "searches.tsv"))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if _, err := fmt.Fprintln(file, "n\tform\tslot\tscope\tstyle\tnarrow\tsize\thttp\tdegraded\tresults\ttotal\tms\tdatabase_cpu_ms\tserver_cpu_ms\tidle_cpus"); err != nil {
		return err
	}
	defer func() { summarize(s, server) }()
	began, silent, warmed, opened := time.Now(), 0, 1, 0
	for at, one := range searches {
		for slot, form := range formOrders[at%len(formOrders)] {
			open, err := db.pool(ctx)
			if err != nil {
				return err
			}
			if fresh := beyond(open, known); fresh > 0 {
				opened += fresh
				maps.Copy(known, open)
				if warmed < warmUpsMost {
					warmed++
					say("%d connections opened since the warm-up, so it runs again before search %d", fresh, one.N)
					if known, err = warmUp(ctx, s, db, server, searches, w, s.warmMost/5); err != nil {
						return err
					}
				}
			}
			row := taken{search: one, form: form, slot: slot + 1}
			databaseBefore, serverBefore := db.usage(ctx), server.usage()
			row.answer = server.search(ctx, one, form)
			row.server = server.usage() - serverBefore
			if err := sleep(ctx, settle); err != nil {
				return err
			}
			databaseAfter, quietFrom := db.usage(ctx), time.Now()
			if err := sleep(ctx, quiet); err != nil {
				return err
			}
			row.database, row.idle = -1, -1
			if quietAfter := db.usage(ctx); databaseBefore >= 0 && databaseAfter >= 0 && quietAfter >= 0 {
				row.database = databaseAfter - databaseBefore
				row.idle = (quietAfter - databaseAfter).Seconds() / time.Since(quietFrom).Seconds()
			}
			server.taken = append(server.taken, row)
			got := row.answer
			if _, err := fmt.Fprintf(file, "%d\t%s\t%d\t%s\t%s\t%s\t%d\t%d\t%s\t%d\t%d\t%.1f\t%s\t%s\t%s\n", one.N, form, row.slot, one.Scope, one.Style, one.Narrow, one.Size,
				got.status, orDash(got.degraded), got.results, got.total, ms(got.took), known(ms(row.database)), known(ms(row.server)), known(row.idle)); err != nil {
				return err
			}
			if silent++; got.status != 0 {
				silent = 0
			}
			if silent == 5 {
				return refuse(exitSearches, "five searches one after the other got no answer, the last of them search %d", one.N)
			}
		}
		if done := at + 1; done%25 == 0 && done < len(searches) {
			each := time.Since(began) / time.Duration(done)
			say("%d of %d searches, about %s left", done, len(searches), (each * time.Duration(len(searches)-done)).Round(time.Second))
		}
		if done := at + 1; time.Since(began) > s.most && done < len(searches) {
			say("WARNING: ended after %d of %d searches, because --most allows %s", done, len(searches), s.most)
			break
		}
	}
	gone, err := db.gone(ctx, known)
	if err != nil {
		return err
	}
	say("counted: %d searches in %s, after %d warm-ups; %d connections opened between the counted searches, and %d closed since the last warm-up", len(server.taken), time.Since(began).Round(time.Second), warmed, opened, gone)
	return nil
}

func beyond(open, known map[int]bool) (n int) {
	for pid := range open {
		if !known[pid] {
			n++
		}
	}
	return n
}

func (db *database) gone(ctx context.Context, known map[int]bool) (int, error) {
	pids := slices.Collect(maps.Keys(known))
	var alive int
	err := db.conn.QueryRow(ctx, `select count(*) from pg_stat_activity where pid = any($1)`, pids).Scan(&alive)
	return len(pids) - alive, err
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func known(value float64) string {
	if value < 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f", value)
}

func at(sorted []float64, part float64) float64 {
	if len(sorted) == 0 {
		return -1
	}
	rank := int(part*float64(len(sorted))+0.999999) - 1
	return sorted[min(max(rank, 0), len(sorted)-1)]
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return -1
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return sum / float64(len(values))
}

func summarize(s settings, server *server) {
	lines := []string{"searches      form  count  http200  degraded     p50     p95     p99     max  over_1s  over_2.5s | database_cpu: mean     p50     p95 | server_cpu: mean | idle_cpus: mean"}
	for _, scope := range []string{"every", "all", "one"} {
		name := map[string]string{"every": "every", "all": "all projects", "one": "one project"}[scope]
		for _, form := range forms {
			var took, database, own, idle []float64
			fine, degraded, overOne, overMore := 0, 0, 0, 0
			for _, row := range server.taken {
				if row.form != form || scope != "every" && row.Scope != scope {
					continue
				}
				took = append(took, ms(row.answer.took))
				if row.database >= 0 {
					database, idle = append(database, ms(row.database)), append(idle, row.idle)
				}
				if row.server >= 0 {
					own = append(own, ms(row.server))
				}
				if row.answer.status == 200 {
					fine++
				}
				if row.answer.degraded != "" {
					degraded++
				}
				if row.answer.took > time.Second {
					overOne++
				}
				if row.answer.took > 2500*time.Millisecond {
					overMore++
				}
			}
			slices.Sort(took)
			slices.Sort(database)
			lines = append(lines, fmt.Sprintf("%-12s  %-4s  %5d  %7d  %8d  %6.0f  %6.0f  %6.0f  %6.0f  %7d  %9d |              %6s  %6s  %6s |            %5s |            %s", name, form, len(took), fine, degraded,
				at(took, 0.5), at(took, 0.95), at(took, 0.99), at(took, 1), overOne, overMore, known(mean(database)), known(at(database, 0.5)), known(at(database, 0.95)), known(mean(own)), known(mean(idle))))
		}
	}
	say("times in milliseconds, processor time in milliseconds of one processor:\n%s", strings.Join(lines, "\n"))
	if err := writeFile(s.out, "summary.txt", lines); err != nil {
		say("WARNING: the summary was not written to a file: %v", err)
	}
}

func writeSteps(ctx context.Context, s settings, db *database, server *server) error {
	if len(server.taken) == 0 {
		return nil
	}
	records, err := db.readRecords(ctx, server.mark)
	if err != nil {
		return err
	}
	lines := []string{"n\tform\tshape\tstatus\tdegraded\tcause\trecord_ms\tembed_wait_ms\tsteps"}
	without, vectors, lost := map[string][]float64{}, map[string]int{}, 0
	for _, row := range server.taken {
		one := records[row.answer.id]
		if one == nil {
			lost++
			continue
		}
		wait := one.step("embed_wait")
		without[row.form] = append(without[row.form], float64(one.TotalUS-wait)/1000)
		if strings.Contains(one.Shape, "vectors") {
			vectors[row.form]++
		}
		var steps []string
		for _, step := range one.Steps {
			steps = append(steps, fmt.Sprintf("%s:%.1f", step.Name, float64(step.US)/1000))
		}
		lines = append(lines, fmt.Sprintf("%d\t%s\t%s\t%s\t%s\t%s\t%.1f\t%.1f\t%s", row.N, row.form, orDash(one.Shape), one.Status, orDash(one.Degraded), orDash(one.Cause), float64(one.TotalUS)/1000, float64(wait)/1000, strings.Join(steps, ",")))
	}
	say("from the server's own records, without the wait for the stand-in's vector (%d answers have no record):", lost)
	for _, form := range forms {
		slices.Sort(without[form])
		say("  %-4s p50 %.0f, p95 %.0f, p99 %.0f ms; %d of %d read meaning_vectors", form, at(without[form], 0.5), at(without[form], 0.95), at(without[form], 0.99), vectors[form], len(without[form]))
	}
	return errors.Join(err, writeFile(s.out, "steps.tsv", lines))
}
