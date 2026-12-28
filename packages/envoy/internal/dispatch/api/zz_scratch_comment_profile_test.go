package api

// SCRATCH for INFRA-9347; never merge. Compiled only through -overlay.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"runtime/pprof"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type scratchTimed struct {
	route string
	took  time.Duration
}

// TestZZScratchCommentWriteProfile runs the phrase bound case's writes and nothing else, then
// dumps pg_stat_statements as the writes left it. SCRATCH_WRITERS=4 sends them as head-3's case
// does (4 at once over 4 issues); SCRATCH_WRITERS=1 sends them one at a time on one issue, as
// main's case does. SCRATCH_OUT names the JSON file written.
func TestZZScratchCommentWriteProfile(t *testing.T) {
	for _, writers := range []int{1, 4} {
		t.Run(fmt.Sprintf("writers=%d", writers), func(t *testing.T) { scratchCommentWriteProfile(t, writers) })
	}
}

func scratchCommentWriteProfile(t *testing.T, writers int) {
	out := os.Getenv("SCRATCH_OUT")
	if out != "" {
		out = fmt.Sprintf("%s.%d.json", out, writers)
	}
	w := newSearchAtCutWorldWith(t, testServerOptions{}, "PHRASEB", "Survey the canal locks", "The lock keeper's log.")
	random := rand.New(rand.NewPCG(phraseBoundSeed, 1))
	filler := make([]string, phraseBoundFiller)
	for index := range filler {
		filler[index] = phraseBoundText(random, phraseBoundFillerChars, phraseBoundNone)
	}
	holdings := make([]phraseBoundHolds, phraseBoundChaff+phraseBoundNeedles)
	before := make([][]string, len(holdings))
	for index := range holdings {
		holdings[index] = phraseBoundApart
		if index >= phraseBoundChaff {
			holdings[index] = phraseBoundTogether
		}
		before[index] = []string{phraseBoundText(random, phraseBoundChars, holdings[index])}
		if index%phraseBoundReplacedEvery == 0 {
			before[index] = append(before[index], phraseBoundText(random, phraseBoundChars, holdings[index]))
		}
	}
	after := make([][]string, len(holdings))
	for range phraseBoundEditsAfter {
		for index := range holdings {
			after[index] = append(after[index], phraseBoundText(random, phraseBoundChars, holdings[index]))
		}
	}
	owners := []string{w.issue}
	if writers > 1 {
		owners = phraseBoundOwners(t, w)
	}
	w.settle(t)
	url := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if from := os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM"); from != "" {
		url = os.Getenv(from)
	}
	admin, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatalf("admin pool: %v", err)
	}
	defer admin.Close()
	var dbid uint32
	if err := w.database.Pool.QueryRow(t.Context(), `select oid from pg_database where datname = current_database()`).Scan(&dbid); err != nil {
		t.Fatalf("dbid: %v", err)
	}
	if _, err := admin.Exec(t.Context(), `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("UNKNOWN: pg_stat_statements is not available on this server: %v", err)
	}
	for _, setting := range []string{`alter system set pg_stat_statements.track_planning = on`, `alter system set pg_stat_statements.track = 'all'`, `select pg_reload_conf()`} {
		if _, err := admin.Exec(t.Context(), setting); err != nil {
			t.Logf("SCRATCH %s: %v", setting, err)
		}
	}
	time.Sleep(time.Second)
	if _, err := admin.Exec(t.Context(), `select pg_stat_statements_reset()`); err != nil {
		t.Fatalf("reset: %v", err)
	}
	var planning string
	if err := admin.QueryRow(t.Context(), `show pg_stat_statements.track_planning`).Scan(&planning); err != nil {
		t.Fatalf("track_planning: %v", err)
	}
	var mu sync.Mutex
	var timed []scratchTimed
	send := func(route, method, target, body string) (string, error) {
		started := time.Now()
		response := dispatchRequest(t, w.handler, method, target, map[string]any{"body": body}, "alice")
		took := time.Since(started)
		mu.Lock()
		timed = append(timed, scratchTimed{route, took})
		mu.Unlock()
		if response.Code/100 != 2 {
			return "", errors.New(method + " " + target + ": " + response.Body.String())
		}
		var decoded struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &decoded)
		return decoded.ID, nil
	}
	atOnce := func(count int, write func(index int) error) {
		indexes := make(chan int, count)
		for index := range count {
			indexes <- index
		}
		close(indexes)
		failed := make([]error, count)
		var group sync.WaitGroup
		for range min(writers, count) {
			group.Go(func() {
				for index := range indexes {
					failed[index] = write(index)
				}
			})
		}
		group.Wait()
		if err := errors.Join(failed...); err != nil {
			t.Fatalf("writes: %v", err)
		}
	}
	phases := map[string]time.Duration{}
	phase := func(name string, run func()) {
		started := time.Now()
		run()
		phases[name] = time.Since(started)
	}
	var cpu bytes.Buffer
	if err := pprof.StartCPUProfile(&cpu); err != nil {
		t.Logf("SCRATCH cpu profile: %v", err)
	}
	posts := make([]string, len(holdings))
	phase("filler", func() {
		atOnce(len(filler), func(index int) error {
			_, err := send("POST comment", http.MethodPost, "/api/v1/issues/"+owners[index%len(owners)]+"/comments", filler[index])
			return err
		})
	})
	phase("posts", func() {
		atOnce(len(posts), func(index int) error {
			id, err := send("POST comment", http.MethodPost, "/api/v1/issues/"+owners[index%len(owners)]+"/comments", before[index][0])
			posts[index] = id
			for _, body := range before[index][1:] {
				if err == nil {
					_, err = send("PATCH comment", http.MethodPatch, "/api/v1/comments/"+id, body)
				}
			}
			return err
		})
	})
	w.cut(t)
	phase("edits", func() {
		atOnce(len(posts), func(index int) error {
			for _, body := range after[index] {
				if _, err := send("PATCH comment", http.MethodPatch, "/api/v1/comments/"+posts[index], body); err != nil {
					return err
				}
			}
			return nil
		})
	})
	pprof.StopCPUProfile()
	t.Logf("SCRATCH CPUPROFILE %d %s", writers, base64.StdEncoding.EncodeToString(cpu.Bytes()))
	phase("settle", func() { w.settle(t) })
	routes := map[string][2]float64{}
	for _, one := range timed {
		sum := routes[one.route]
		routes[one.route] = [2]float64{sum[0] + 1, sum[1] + one.took.Seconds()}
	}
	rows, err := admin.Query(t.Context(), `
		select queryid::text, toplevel, calls, plans, total_plan_time, total_exec_time, rows,
		       shared_blks_hit + shared_blks_read, shared_blks_dirtied, wal_bytes::float8, query
		  from pg_stat_statements where dbid = $1`, dbid)
	if err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	type statement struct {
		QueryID  string  `json:"queryid"`
		Toplevel bool    `json:"toplevel"`
		Calls    int64   `json:"calls"`
		Plans    int64   `json:"plans"`
		PlanMS   float64 `json:"plan_ms"`
		ExecMS   float64 `json:"exec_ms"`
		Rows     int64   `json:"rows"`
		Blocks   int64   `json:"blocks"`
		Dirtied  int64   `json:"dirtied"`
		WAL      float64 `json:"wal_bytes"`
		Query    string  `json:"query"`
	}
	var statements []statement
	for rows.Next() {
		var s statement
		if err := rows.Scan(&s.QueryID, &s.Toplevel, &s.Calls, &s.Plans, &s.PlanMS, &s.ExecMS, &s.Rows, &s.Blocks, &s.Dirtied, &s.WAL, &s.Query); err != nil {
			t.Fatalf("scan: %v", err)
		}
		statements = append(statements, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	sort.Slice(statements, func(i, j int) bool {
		return statements[i].PlanMS+statements[i].ExecMS > statements[j].PlanMS+statements[j].ExecMS
	})
	phaseSeconds := map[string]float64{}
	for name, took := range phases {
		phaseSeconds[name] = took.Seconds()
	}
	if len(statements) > 80 {
		statements = statements[:80]
	}
	for index := range statements {
		if len(statements[index].Query) > 600 {
			statements[index].Query = statements[index].Query[:600]
		}
	}
	encoded, err := json.Marshal(map[string]any{
		"writers": writers, "owners": len(owners), "track_planning": planning, "phases_s": phaseSeconds,
		"routes": routes, "statements": statements,
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if out != "" {
		if err := os.WriteFile(out, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", out, err)
		}
	}
	t.Logf("SCRATCH PROFILE %s", encoded)
}
