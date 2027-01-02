//go:build multiprocess && testhooks

package main

import (
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

// NATS cannot be reached by either server for a while. The rows wait, and the next holder publishes them.
func TestZZPathNATSAway(t *testing.T) {
	for round := range 2 {
		t.Run(fmt.Sprintf("round_%d", round), func(t *testing.T) {
			r := zzStart(t, zzSize())
			for _, proxy := range r.pair.proxies {
				proxy.Cut()
			}
			time.Sleep(12 * time.Second)
			before := len(zzOrders(t, r.pair.database, r.project))
			r.close(r.sur)
			r.close(r.pub)
			time.Sleep(12 * time.Second)
			away, waiting := len(zzOrders(t, r.pair.database, r.project))-before, r.waiting()
			for _, proxy := range r.pair.proxies {
				proxy.Restore()
			}
			took := r.await("NATS is back", 40*time.Second)
			t.Logf("ZZPATH nats_away round=%d events_while_away=%d rows_waiting_while_away=%d event_after_the_return_ms=%d", round, away, waiting, took.Milliseconds())
			if away == 0 && waiting == 0 {
				t.Error("ZZBAD two saves left neither an event nor a row")
			}
			again := r.close(r.sur)
			r.await("the next save", 15*time.Second)
			t.Logf("ZZPATH nats_away round=%d the_next_event_after_ms=%d", round, time.Since(again).Milliseconds())
			r.check("nats_away", r.sur)
		})
	}
}

// Twelve projects are saved at once. The publisher works on four at a time.
func TestZZPathManyProjects(t *testing.T) {
	r := zzStart(t, zzSize())
	const projects = 12
	keys := make([]string, projects)
	names := make([]string, projects)
	for i := range projects {
		names[i] = uniqueProjectKey(t, "ZZM")
		r.sur.createProject(t, names[i], "One of many "+names[i])
		keys[i], _ = r.sur.createIssueIn(t, names[i], "To close", "")
		r.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
			select $1::text || '-' || n, $1, n, 'In the order', 'todo', '{"kind":"user","id":"alice"}', 'm' || lpad(n::text, 6, '0')
			  from generate_series(1001, 1000 + $2::int) n`, names[i], zzSize())
	}
	r.exec(`analyze issues`)
	for round := range 3 {
		status, held := "todo", true
		if round%2 == 1 {
			status, held = "done", false
		}
		var saving sync.WaitGroup
		for i, key := range keys {
			by := []*dispatchProcess{r.pub, r.sur}[i%2]
			saving.Go(func() {
				if _, err := by.tryCall(http.MethodPatch, "/api/v2/issues/"+key, fmt.Sprintf(`{"status":%q}`, status), http.StatusOK); err != nil {
					t.Error(err)
				}
			})
		}
		saving.Wait()
		began, left := time.Now(), projects
		for time.Since(began) < 30*time.Second && left > 0 {
			left = 0
			for i, name := range names {
				orders := zzOrders(t, r.pair.database, name)
				if len(orders) == 0 || slices.Contains(orders[len(orders)-1].keys, keys[i]) != held {
					left++
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		took := time.Since(began)
		t.Logf("ZZPATH many_projects round=%d projects=%d all_right_after_ms=%d left=%d", round, projects, took.Milliseconds(), left)
		if left > 0 || took > 10*time.Second {
			t.Errorf("ZZBAD many_projects round %d: %d of %d projects without their order after %s", round, left, projects, took)
		}
	}
}
