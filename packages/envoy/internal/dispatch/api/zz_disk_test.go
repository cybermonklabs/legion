package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type zzDisk struct {
	tempRead, tempWritten, sharedRead, sharedHit, dirtied, written, localRead, localWritten float64
	sorts, hashes, others                                                                   []string
	eventRows                                                                               float64
}

func (d *zzDisk) walk(node map[string]any) {
	number := func(name string) float64 { value, _ := node[name].(float64); return value }
	kind, _ := node["Node Type"].(string)
	if method, ok := node["Sort Method"].(string); ok {
		space, _ := node["Sort Space Type"].(string)
		d.sorts = append(d.sorts, fmt.Sprintf("%s %s %.0f kB", method, space, number("Sort Space Used")))
	}
	for _, group := range []string{"Full-sort Groups", "Pre-sorted Groups"} {
		if found, ok := node[group].(map[string]any); ok {
			text, _ := json.Marshal(found)
			d.sorts = append(d.sorts, kind+" "+string(text))
		}
	}
	if _, ok := node["Hash Batches"]; ok {
		d.hashes = append(d.hashes, fmt.Sprintf("%s batches %.0f of %.0f planned, %.0f kB", kind, number("Hash Batches"), number("Original Hash Batches"), number("Peak Memory Usage")))
	}
	if _, ok := node["HashAgg Batches"]; ok {
		d.hashes = append(d.hashes, fmt.Sprintf("%s batches %.0f, %.0f kB, disk %.0f kB", kind, number("HashAgg Batches"), number("Peak Memory Usage"), number("Disk Usage")))
	}
	if storage, ok := node["Storage"].(string); ok {
		d.others = append(d.others, fmt.Sprintf("%s %s %.0f kB", kind, storage, number("Maximum Storage")))
	}
	if _, ok := node["Cache Evictions"]; ok {
		d.others = append(d.others, fmt.Sprintf("%s evictions %.0f overflows %.0f, %.0f kB", kind, number("Cache Evictions"), number("Cache Overflows"), number("Peak Memory Usage")))
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		d.walk(child.(map[string]any))
	}
}

func zzLargest(found []string) string {
	disk, most := 0, map[string]float64{}
	for _, one := range found {
		lower := strings.ToLower(one)
		if strings.Contains(lower, "disk") && !strings.Contains(lower, "disk 0 kb") || strings.Contains(lower, "external") {
			disk++
		}
		var size float64
		for index, field := range strings.Fields(one) {
			if strings.TrimSuffix(field, ",") == "kB" {
				_, _ = fmt.Sscan(strings.Fields(one)[index-1], &size)
				break
			}
		}
		kind := strings.Fields(one)[0]
		most[kind] = max(most[kind], size)
	}
	kinds := []string{}
	for kind, size := range most {
		kinds = append(kinds, fmt.Sprintf("%s at most %.0f kB", kind, size))
	}
	sort.Strings(kinds)
	return fmt.Sprintf("%d, %d on disk (%s)", len(found), disk, strings.Join(kinds, "; "))
}

func TestZZDisk(t *testing.T) {
	database, place := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	step := os.Getenv("ZZ_STEP")
	out, err := os.Create(os.Getenv("ZZ_OUT") + "." + step + ".disk.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	fmt.Println("ZZSERVER", step, w.texts(`select string_agg(format('%s=%s', name, current_setting(name)), ' ' order by name) from pg_settings
		where name in ('work_mem', 'shared_buffers', 'hash_mem_multiplier', 'temp_buffers', 'effective_cache_size', 'jit', 'io_method', 'temp_file_limit', 'server_version', 'random_page_cost', 'synchronous_commit', 'maintenance_work_mem', 'track_io_timing')`)[0])
	fmt.Println("ZZSIZE", step, w.texts(`select format('database %s, events %s with its indexes %s, asks %s', pg_size_pretty(pg_database_size(current_database())),
		pg_size_pretty(pg_relation_size('public.events')), pg_size_pretty(pg_total_relation_size('public.events')), pg_size_pretty(pg_total_relation_size('public.asks')))`)[0])
	handler, capture := w.capturing()
	conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	if _, err := conn.Exec(t.Context(), "set track_io_timing = on"); err != nil {
		fmt.Println("ZZNOTE track_io_timing stays off:", err)
	}
	io := func() map[string]float64 {
		found := map[string]float64{}
		for _, line := range w.texts(`select format('%s|%s', what, value) from (
			select 'client reads of ' || object || ' (' || context || ')' as what, coalesce(reads, 0) + coalesce(writes, 0) + coalesce(extends, 0) as value from pg_stat_io where backend_type = 'client backend' and object in ('relation', 'temp relation')
			union all select 'temp files', temp_files from pg_stat_database where datname = current_database()
			union all select 'temp bytes', temp_bytes from pg_stat_database where datname = current_database()
			union all select 'blocks read', blks_read from pg_stat_database where datname = current_database()
			union all select 'blocks hit', blks_hit from pg_stat_database where datname = current_database()) x`) {
			name, value, _ := strings.Cut(line, "|")
			var number float64
			_, _ = fmt.Sscan(value, &number)
			found[name] = number
		}
		return found
	}
	for _, target := range place.Finish {
		if !strings.Contains(target.Target, "/asks/open") {
			continue
		}
		for _, at := range place.Times {
			if at.Name != "recent" && os.Getenv("ZZ_ALL_TIMES") == "" {
				continue
			}
			path := strings.ReplaceAll(target.Target, "THREE_DAYS_BEFORE", url.QueryEscape(at.At.UTC().Add(-72*time.Hour).Format(time.RFC3339)))
			first, _ := w.ask(handler, path, at.At)
			for range 4 {
				w.ask(handler, path, at.At)
			}
			capture.take()
			time.Sleep(10500 * time.Millisecond)
			before := io()
			took := []float64{}
			for range 20 {
				one, _ := w.ask(handler, path, at.At)
				took = append(took, zzMS(one))
			}
			statements := capture.take()
			statements = statements[:len(statements)/20]
			time.Sleep(10500 * time.Millisecond)
			after := io()
			sort.Float64s(took)
			changes := []string{}
			for name, value := range after {
				if value != before[name] {
					changes = append(changes, fmt.Sprintf("%s +%.0f", name, value-before[name]))
				}
			}
			sort.Strings(changes)
			fmt.Printf("ZZREQUEST %s | %s %s | first %.0f ms, then 20 requests: median %.0f, 19th %.0f, slowest %.0f ms, %d statements each | the server's counters over the 20: %s\n",
				step, target.Name, at.Name, zzMS(first), took[10], took[18], took[19], len(statements), strings.Join(changes, ", "))
			for index, statement := range statements {
				head := strings.ToLower(strings.TrimSpace(statement.sql))
				if !strings.HasPrefix(head, "select") && !strings.HasPrefix(head, "with") && !strings.HasPrefix(head, "/*") {
					fmt.Printf("ZZOTHER %s statement %d is no select: %.120s\n", step, index+1, strings.Join(strings.Fields(statement.sql), " "))
					continue
				}
				var text []byte
				var most zzDisk
				var settings any
				execution, reads := []float64{}, []float64{}
				for turn := range 5 {
					if err := conn.QueryRow(t.Context(), "explain (analyze, buffers, settings, wal, summary, format json) "+statement.sql,
						append([]any{pgx.QueryExecModeCacheDescribe}, statement.args...)...).Scan(&text); err != nil {
						t.Fatalf("explain %.200s: %v", statement.sql, err)
					}
					var explained []map[string]any
					if err := json.Unmarshal(text, &explained); err != nil {
						t.Fatal(err)
					}
					plan := explained[0]["Plan"].(map[string]any)
					number := func(name string) float64 { value, _ := plan[name].(float64); return value }
					took, _ := explained[0]["Execution Time"].(float64)
					execution = append(execution, took)
					reads = append(reads, number("Shared Read Blocks"))
					settings = explained[0]["Settings"]
					if turn == 0 {
						continue
					}
					most.tempRead, most.tempWritten = max(most.tempRead, number("Temp Read Blocks")), max(most.tempWritten, number("Temp Written Blocks"))
					most.sharedRead, most.sharedHit = max(most.sharedRead, number("Shared Read Blocks")), max(most.sharedHit, number("Shared Hit Blocks"))
					most.dirtied, most.written = max(most.dirtied, number("Shared Dirtied Blocks")), max(most.written, number("Shared Written Blocks"))
					most.localRead, most.localWritten = max(most.localRead, number("Local Read Blocks")), max(most.localWritten, number("Local Written Blocks"))
					most.sorts, most.hashes, most.others = nil, nil, nil
					most.walk(plan)
				}
				line, _ := json.Marshal(map[string]any{"step": step, "target": target.Name, "at": at.Name, "statement": index + 1, "sql": statement.sql, "plan": json.RawMessage(text)})
				_, _ = out.Write(append(line, '\n'))
				given, _ := json.Marshal(settings)
				fmt.Printf("ZZDISK %s | %s %s statement %d | execution %.0f ms | temp read %.0f written %.0f | shared hit %.0f read %.0f dirtied %.0f written %.0f (reads by turn %v) | local %.0f %.0f | sorts %s | hashes %s | other %s | settings %s | %.90s\n",
					step, target.Name, at.Name, index+1, zzMedian(execution), most.tempRead, most.tempWritten, most.sharedHit, most.sharedRead, most.dirtied, most.written, reads,
					most.localRead, most.localWritten, zzLargest(most.sorts), zzLargest(most.hashes), zzLargest(most.others), given, strings.Join(strings.Fields(statement.sql), " "))
			}
		}
	}
}
