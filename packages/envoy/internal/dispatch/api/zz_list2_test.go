package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type zzListRoute struct {
	name, target string
	turns        int
}

func (w *zzWorld) emptyListCaches() {
	w.t.Helper()
	ctx := w.t.Context()
	conn, err := pgx.ConnectConfig(ctx, w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var data string
	if err := conn.QueryRow(ctx, "select current_setting('data_directory')").Scan(&data); err != nil {
		w.t.Fatal(err)
	}
	for _, statement := range []string{"checkpoint", "select pg_buffercache_evict_all()",
		`copy (select 1) to program 'cat > /dev/null; sync; find ` + data + `/base ` + data + `/global -type f -exec dd if={} of=/dev/null iflag=nocache count=0 status=none \;'`} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			w.t.Fatal(err)
		}
	}
}

func TestZZListRows(t *testing.T) {
	zzNow = true
	w := newZZWorld(t)
	w.exec(`create extension if not exists pg_buffercache`)
	w.exec(`select setval(pg_get_serial_sequence('public.events', 'id'), (select max(id) from public.events))`)
	w.exec(`update public.issues i set last_seq = e.seq, last_event_at = e.at, last_event_at_seq = e.seq, updated_at = greatest(i.updated_at, e.at)
		from (select issue_key, max(seq) as seq, max(created_at) as at from public.events where issue_key is not null group by 1) e where e.issue_key = i.key and i.last_seq < e.seq`)
	w.exec(`vacuum analyze public.issues`)
	w.exec(`vacuum analyze public.events`)
	out, err := os.Create(os.Getenv("ZZ_OUT") + ".plans.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	project := url.QueryEscape(w.project)
	var times []zzTimes
	for _, share := range []struct {
		name string
		part float64
	}{{"a day", 0.089}, {"a month", 0.62}} {
		var at time.Time
		if err := w.database.Pool.QueryRow(t.Context(), `select updated_at + interval '1 microsecond' from public.issues where project_key = $1 order by updated_at desc
			offset (select (count(*) * $2::float8)::int from public.issues where project_key = $1) limit 1`, w.project, share.part).Scan(&at); err != nil {
			t.Fatal(err)
		}
		times = append(times, zzTimes{share.name, at})
	}
	times = append(times, zzTimes{"half", w.times[1].at})
	serve, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: w.database, cutStatementBound: pastTheRun})
	keys := w.texts(`select key from public.issues where project_key = $1 and closed_at is null order by md5(key) limit 400`, w.project)
	outcome := map[string]int{}
	write := func(index int) {
		t.Helper()
		key, method, target, body := keys[index%len(keys)], http.MethodPatch, "", any(nil)
		what := index % 10
		switch what {
		case 0, 1:
			body = map[string]any{"status": "done"}
		case 2:
			body = map[string]any{"title": fmt.Sprintf("Written by the list trial, number %d", index)}
		case 3:
			body = map[string]any{"assignee": "alice"}
		case 4:
			body = map[string]any{"priority": index % 4}
		case 5:
			body = map[string]any{"status": "in_progress"}
		case 6:
			body = map[string]any{"labels": []string{"legion", "person-request"}}
		default:
			method, target, body = http.MethodPost, "/comments", map[string]any{"body": "A comment of the list trial."}
		}
		response := dispatchRequest(t, serve, method, "/api/v1/issues/"+key+target, body, "alice")
		outcome[fmt.Sprintf("%d:%d", what, response.Code)]++
		if response.Code/100 != 2 && outcome[fmt.Sprintf("%d:%d", what, response.Code)] == 1 {
			fmt.Printf("ZZWRITE %s %s%s answered %d %.200s\n", method, key, target, response.Code, response.Body.String())
		}
	}
	for index := range 150 {
		write(index)
	}
	var hour time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&hour); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	for index := range 217 {
		write(150 + index)
	}
	fmt.Printf("ZZWRITES %v\n", outcome)
	times = append([]zzTimes{{"an hour", hour}}, times...)
	w.exec(`vacuum analyze public.issues`)
	for _, at := range times {
		fmt.Printf("ZZAT %s %s: %s\n", at.name, at.at.UTC().Format(time.RFC3339Nano), w.texts(`select format('%s of %s issues of the project changed after it, %s of them in a state event; %s events after it', count(*) filter (where i.updated_at > $2), count(*),
			count(*) filter (where i.updated_at > $2 and exists (select from public.events e where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at > $2)),
			(select count(*) from public.events where created_at > $2)) from public.issues i where project_key = $1`, w.project, at.at)[0])
	}
	parent := w.texts(`select parent_key from public.issues where parent_key is not null and project_key = $1 group by 1 order by count(*) desc offset 3 limit 1`, w.project)[0]
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s events; %s issues, %s in the largest project %s, %s of them open; the label is on %s, %s state events', (select count(*) from public.events), (select count(*) from public.issues),
		(select count(*) from public.issues where project_key = $1), $1::text, (select count(*) from public.issues where project_key = $1 and closed_at is null),
		(select count(*) from public.issues where labels @> '{person-request}'), (select count(*) from public.events where type in ('issue.created', 'issue.updated', 'issue.closed')))`, w.project)[0])
	routes := []zzListRoute{
		{"open by a label", "/api/v1/issues?label=person-request&open=true&project=" + project, 40},
		{"children of one issue", "/api/v1/issues?parent=" + parent + "&project=" + project, 10},
		{"in progress, every row", "/api/v1/issues?status=in_progress&project=" + project, 10},
		{"page of 50", "/api/v1/issues?limit=50&project=" + project, 40},
		{"page of 50 at 5,000", "/api/v1/issues?limit=50&offset=5000&project=" + project, 40},
		{"page of 250", "/api/v1/issues?limit=250&project=" + project, 10},
		{"page of 50, one status", "/api/v1/issues?limit=50&status=todo&project=" + project, 40},
		{"every project, page of 50", "/api/v1/issues?limit=50", 40},
		{"every project, by rank", "/api/v1/issues?limit=50&order=rank", 40},
		{"open, every row", "/api/v1/issues?open=true&project=" + project, 5},
		{"the project, every row", "/api/v1/issues?project=" + project, 3},
	}
	forms := []struct {
		name string
		form int32
	}{{"today", 0}, {"unchanged rows", zzParentsByKey | zzRowUnchanged}, {"and listed rows", zzParentsByKey | zzRowUnchanged | zzWholeRow}}
	record, capture := w.capturing()
	pairs, different := 0, 0
	same := func(at zzTimes, name, target string) {
		zzListForm.Store(0)
		_, base := w.ask(serve, target, at.at)
		for _, form := range forms[1:] {
			zzListForm.Store(form.form)
			_, answer := w.ask(serve, target, at.at)
			pairs++
			if answer != base {
				different++
				split := 0
				for split < min(len(base), len(answer)) && base[split] == answer[split] {
					split++
				}
				fmt.Printf("ZZDIFFERENT %s | %s | %s: %d and %d bytes, at %d: %.120q and %.120q\n", at.name, form.name, name, len(base), len(answer), split, base[max(0, split-60):], answer[max(0, split-60):])
			}
		}
	}
	turns := func(route zzListRoute) int {
		if os.Getenv("ZZ_SCALE") != "1" {
			return 2
		}
		return route.turns
	}
	for _, at := range times {
		for _, route := range routes {
			took, bytes := map[string][]float64{}, 0
			for turn := range turns(route) + 1 {
				for _, form := range forms {
					zzListForm.Store(form.form)
					spent, answer := w.ask(serve, route.target, at.at)
					if turn > 0 {
						took[form.name] = append(took[form.name], float64(spent.Microseconds())/1000)
					}
					bytes = len(answer)
				}
			}
			for _, form := range forms {
				spent := slices.Sorted(slices.Values(took[form.name]))
				fmt.Printf("ZZTIME %-8s | %-26s | %-20s | median %6.0f, 19th of 20 %6.0f, slowest %6.0f ms of %d | %d bytes\n", at.name, route.name, form.name,
					spent[len(spent)/2], spent[max(0, len(spent)*19/20-1)], spent[len(spent)-1], len(spent), bytes)
			}
			same(at, route.name, route.target)
		}
		w.stage("timed " + at.name)
	}
	since := url.QueryEscape(times[1].at.UTC().Add(-24 * time.Hour).Format(time.RFC3339))
	var filters []string
	for _, key := range w.texts(`select key from public.projects order by key`) {
		for _, filter := range []string{"&limit=50", "&label=legion", "&open=true&limit=20&offset=30", "&status=done&closed_since=" + since, "&updated_since=" + since, "&priority=1", "&priority=none&limit=50",
			"&advances=none&limit=30", "&order=rank&limit=50", "&open=true&order=rank", "&limit=50&offset=100000", "&updated_since=" + since + "&limit=50", "&closed_before=" + since + "&limit=50", "&status=todo&status=in_progress&limit=50", "&moved=true&limit=20", "&own=true&advances=none&limit=20"} {
			filters = append(filters, "/api/v1/issues?project="+url.QueryEscape(key)+filter)
		}
	}
	for _, at := range times {
		for index, target := range filters {
			if index%3 == 0 {
				same(at, target, target)
			}
		}
	}
	fmt.Printf("ZZPAIRS %d answers compared, %d differ\n", pairs, different)
	w.stage("answers compared")

	conn, err := pgx.ConnectConfig(t.Context(), w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	read := func(route zzListRoute, form int32, at zzTimes) (planning, execution, buffers, blocks float64, plans []zzPlan) {
		zzListForm.Store(form)
		capture.take()
		w.ask(record, route.target, at.at)
		plans = w.explain(conn, capture.take())
		for _, plan := range plans {
			var explained []struct{ Plan map[string]any }
			if err := json.Unmarshal(plan.raw, &explained); err != nil {
				t.Fatal(err)
			}
			read, _ := explained[0].Plan["Shared Read Blocks"].(float64)
			planning, execution, buffers, blocks = planning+plan.planning, execution+plan.execution, buffers+plan.buffers, blocks+read
		}
		return planning, execution, buffers, blocks, plans
	}
	for _, at := range times[:3] {
		for _, route := range routes {
			for _, form := range forms {
				w.timing = false
				read(route, form.form, at)
				planning, execution, buffers, _, _ := read(route, form.form, at)
				fmt.Printf("ZZWHOLE %-8s | %-26s | %-20s | planning %5.1f execution %6.1f ms, %7.0f blocks touched\n", at.name, route.name, form.name, planning, execution, buffers)
				w.timing = true
				_, _, _, _, plans := read(route, form.form, at)
				for _, plan := range plans {
					line, _ := json.Marshal(map[string]any{"variant": form.name, "at": at.name, "route": route.name, "plan": json.RawMessage(plan.raw), "sql": plan.text})
					fmt.Fprintln(out, string(line))
				}
			}
		}
	}
	w.stage("statements explained")
	w.timing = false
	for _, route := range []zzListRoute{routes[0], routes[3], routes[8], routes[2]} {
		for _, form := range forms {
			zzListForm.Store(form.form)
			capture.take()
			w.ask(record, route.target, times[0].at)
			statements := capture.take()
			w.emptyListCaches()
			fresh, err := pgx.ConnectConfig(t.Context(), w.database.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			var ms, blocks float64
			for _, plan := range w.explain(fresh, statements) {
				var explained []struct{ Plan map[string]any }
				if err := json.Unmarshal(plan.raw, &explained); err != nil {
					t.Fatal(err)
				}
				read, _ := explained[0].Plan["Shared Read Blocks"].(float64)
				ms, blocks = ms+plan.planning+plan.execution, blocks+read
			}
			_ = fresh.Close(t.Context())
			fmt.Printf("ZZCOLD %-26s | %-20s | %6.0f blocks from the disk, %6.0f ms\n", route.name, form.name, blocks, ms)
		}
	}
	w.stage("cold lists read")
	zzListForm.Store(0)
	if different > 0 {
		t.Errorf("%d answers differ", different)
	}
}
