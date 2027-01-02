//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

type zzOrder struct {
	id, revision, rank int64
	actor              string
	keys               []string
}

func zzOrders(t *testing.T, database *store.Store, project string) []zzOrder {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, (payload #>> '{rank_order,revision}')::bigint, coalesce((payload->>'rank_revision')::bigint, -1),
			(actor->>'kind') || '/' || (actor->>'id'), payload #> '{rank_order,keys}'
		  from events where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
		 order by seq`, project)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var orders []zzOrder
	for rows.Next() {
		var o zzOrder
		if err := rows.Scan(&o.id, &o.revision, &o.rank, &o.actor, &o.keys); err != nil {
			t.Fatal(err)
		}
		orders = append(orders, o)
	}
	return orders
}

type zzRig struct {
	t        *testing.T
	pair     *dispatchPair
	pub, sur *dispatchProcess
	project  string
	closable []string
	closed   int
	head     uint64
	dups     func() (messages, repeated int)
}

func zzStart(t *testing.T, ordered int) *zzRig {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	conn := testnats.Connect(t, pair.nats)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := waitForPublisher(t, pair)
	r := &zzRig{t: t, pair: pair, pub: pub, sur: pair.other(pub), project: uniqueProjectKey(t, "ZZK")}
	r.sur.createProject(t, r.project, "Killed publisher "+r.project)
	for range 6 {
		key, _ := r.sur.createIssueIn(t, r.project, "To close", "")
		r.closable = append(r.closable, key)
	}
	r.exec(`update issues set status = 'in_progress' where key = any($1)`, r.closable)
	r.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
		select $1::text || '-' || n, $1, n, 'In the order', 'todo', '{"kind":"user","id":"alice"}', 'm' || lpad(n::text, 6, '0')
		  from generate_series(1001, 1000 + $2::int) n`, r.project, ordered)
	r.exec(`analyze issues`)
	r.head = streamHead(t, js)
	r.close(r.sur)
	r.await("the first order", 30*time.Second)
	r.dups = func() (messages, repeated int) {
		seen := map[string]int{}
		for _, m := range readStreamMessagesFrom(t, js, r.head) {
			var e struct {
				Type    string `json:"type"`
				Project string `json:"project_key"`
				Payload struct {
					Order json.RawMessage `json:"rank_order"`
				} `json:"payload"`
			}
			if json.Unmarshal([]byte(m.item.Payload), &e) != nil || e.Type != "project.updated" || len(e.Payload.Order) == 0 {
				continue
			}
			messages++
			seen[m.subject+" "+m.item.EventID]++
		}
		for _, n := range seen {
			if n > 1 {
				repeated++
			}
		}
		return messages, repeated
	}
	return r
}

func (r *zzRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pair.database.Pool.Exec(r.t.Context(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", strings.Fields(sql)[0], err)
	}
}

func (r *zzRig) close(p *dispatchProcess) time.Time {
	r.t.Helper()
	key := r.closable[r.closed]
	r.closed++
	began := time.Now()
	p.call(r.t, http.MethodPatch, "/api/v2/issues/"+key, `{"status":"done"}`, http.StatusOK)
	r.t.Logf("ZZSAVE %s closed in %dms", key, time.Since(began).Milliseconds())
	return time.Now()
}

func (r *zzRig) waiting() (rows int) {
	r.t.Helper()
	if err := r.pair.database.Pool.QueryRow(r.t.Context(), `select count(*) from delivery_rank_order_wakes where project_key = $1`, r.project).Scan(&rows); err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r *zzRig) await(what string, limit time.Duration) time.Duration {
	r.t.Helper()
	want := r.closable[:r.closed]
	began := time.Now()
	for time.Since(began) < limit {
		orders := zzOrders(r.t, r.pair.database, r.project)
		if len(orders) > 0 && r.waiting() == 0 {
			keys := orders[len(orders)-1].keys
			if !slices.ContainsFunc(want, func(k string) bool { return slices.Contains(keys, k) }) {
				return time.Since(began)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Errorf("ZZLATE %s: no event within %s, rows waiting %d, events %d", what, limit, r.waiting(), len(zzOrders(r.t, r.pair.database, r.project)))
	return -1
}

func (r *zzRig) check(mode string, reader *dispatchProcess) {
	r.t.Helper()
	time.Sleep(1500 * time.Millisecond)
	waitForEveryEventPublished(r.t, r.pair.database)
	orders := zzOrders(r.t, r.pair.database, r.project)
	rising, signed, same := true, true, true
	var revisions []string
	for i, o := range orders {
		rising = rising && (i == 0 || o.revision > orders[i-1].revision)
		signed = signed && o.actor == "system/dispatch"
		same = same && o.rank == o.revision
		revisions = append(revisions, strconv.FormatInt(o.revision, 10))
	}
	var read struct {
		Revision int64    `json:"revision"`
		Keys     []string `json:"keys"`
	}
	if err := json.Unmarshal(reader.call(r.t, http.MethodGet, "/api/v2/projects/"+r.project+"/rank-order", "", http.StatusOK), &read); err != nil {
		r.t.Fatal(err)
	}
	last := orders[len(orders)-1]
	right := last.revision == read.Revision && slices.Equal(last.keys, read.Keys)
	messages, repeated := r.dups()
	r.t.Logf("ZZCHECK %s saves=%d events=%d revisions=%s rising=%t signed_by_dispatch=%t own_revision=%t newest_is_right=%t left_rows=%d sent=%d sent_twice=%d",
		mode, r.closed, len(orders), strings.Join(revisions, ","), rising, signed, same, right, r.waiting(), messages, repeated)
	signed = signed || os.Getenv("ZZ_ANY_SIGNER") != ""
	if !rising || !signed || !same || !right || repeated > 0 || messages == 0 || r.waiting() > 0 {
		r.t.Errorf("ZZBAD %s: last event %+v, read revision %d", mode, orders[len(orders)-1].revision, read.Revision)
	}
}

func zzSize() int {
	if n, err := strconv.Atoi(os.Getenv("ZZ_ORDERED")); err == nil {
		return n
	}
	return 20
}

func zzGate(r *zzRig) *eventsGate {
	return shutEventsGate(r.t, r.pair.database, `
		create trigger events_gate before insert on events for each row
		when (new.type = 'project.updated' and jsonb_typeof(new.payload->'rank_order') = 'object')`)
}

func TestZZPublisherKilled(t *testing.T) {
	const limit = 10 * time.Second
	for _, mode := range strings.Split(os.Getenv("ZZ_MODES"), ",") {
		for round := range 3 {
			t.Run(fmt.Sprintf("%s_%d", mode, round), func(t *testing.T) {
				r := zzStart(t, zzSize())
				var saved, killed time.Time
				kill := func() {
					killed = r.pub.signal(t, syscall.SIGKILL)
					r.pub.WaitExit(t, "SIGKILL")
				}
				reader := r.sur
				switch mode {
				case "no_kill":
					saved = r.close(r.sur)
				case "row_waits":
					r.pub.signal(t, syscall.SIGSTOP)
					saved = r.close(r.sur)
					if r.waiting() == 0 {
						t.Fatal("ZZBAD no row waits behind the frozen publisher")
					}
					kill()
				case "in_its_write":
					gate := zzGate(r)
					saved = r.close(r.sur)
					gate.await(t, "the publisher's write at the gate", func(n int) bool { return n != 0 })
					kill()
					gate.open(t)
				case "in_its_read":
					saved = r.close(r.sur)
					time.Sleep(300 * time.Millisecond)
					kill()
				case "right_after_its_own_answer":
					saved = r.close(r.pub)
					kill()
				case "stopped_in_order":
					r.pub.signal(t, syscall.SIGSTOP)
					saved = r.close(r.sur)
					killed = r.pub.signal(t, syscall.SIGTERM)
					r.pub.signal(t, syscall.SIGCONT)
					r.pub.WaitExit(t, "SIGTERM")
				case "frozen_before_its_write":
					r.close(r.sur)
					time.Sleep(700 * time.Millisecond)
					r.pub.signal(t, syscall.SIGSTOP)
					saved = r.close(r.sur)
				case "frozen_then_woken":
					r.pub.signal(t, syscall.SIGSTOP)
					saved = r.close(r.sur)
				default:
					t.Fatalf("no mode %q", mode)
				}
				atKill := len(zzOrders(t, r.pair.database, r.project))
				r.await(mode, 3*limit)
				fromSave, fromKill := time.Since(saved), time.Duration(0)
				if !killed.IsZero() {
					fromKill = time.Since(killed)
				}
				t.Logf("ZZKILL %s ordered=%d round=%d events_at_the_kill=%d event_after_save_ms=%d after_kill_ms=%d", mode, zzSize(), round, atKill, fromSave.Milliseconds(), fromKill.Milliseconds())
				if fromSave > limit {
					t.Errorf("ZZLATE %s: the event came %s after its save", mode, fromSave)
				}
				if mode == "frozen_then_woken" {
					r.close(r.sur)
					r.pub.signal(t, syscall.SIGCONT)
					r.await(mode+" after the wake", 3*limit)
				}
				if mode == "frozen_before_its_write" {
					before := len(zzOrders(t, r.pair.database, r.project))
					r.pub.signal(t, syscall.SIGCONT)
					time.Sleep(5 * time.Second)
					t.Logf("ZZKILL %s events_added_by_the_woken_one=%d", mode, len(zzOrders(t, r.pair.database, r.project))-before)
				}
				again := r.close(reader)
				r.await(mode+" the next save", limit)
				t.Logf("ZZNEXT %s the_next_event_after_ms=%d", mode, time.Since(again).Milliseconds())
				r.check(mode, reader)
			})
		}
	}
}

// A publisher that freezes inside its write holds the project's lock. It reports how long a save waits then.
func TestZZPublisherFrozenInItsWrite(t *testing.T) {
	r := zzStart(t, zzSize())
	gate := zzGate(r)
	saved := r.close(r.sur)
	gate.await(t, "the publisher's write at the gate", func(n int) bool { return n != 0 })
	frozen := r.pub.signal(t, syscall.SIGSTOP)
	gate.open(t)
	answered := make(chan time.Duration, 1)
	key := r.closable[r.closed]
	r.closed++
	go func() {
		began := time.Now()
		_, err := r.sur.tryCall(http.MethodPatch, "/api/v2/issues/"+key, `{"status":"done"}`, http.StatusOK)
		t.Logf("ZZFROZEN the save answered %v after %dms", err, time.Since(began).Milliseconds())
		answered <- time.Since(began)
	}()
	select {
	case took := <-answered:
		t.Logf("ZZFROZEN a save of the same project waited %dms for the frozen publisher", took.Milliseconds())
	case <-time.After(60 * time.Second):
		t.Logf("ZZFROZEN a save of the same project still waits after 60s")
	}
	got := r.await("the event behind the frozen write", 60*time.Second)
	t.Logf("ZZFROZEN the event came %dms after the first save, %dms after the freeze (await %dms)", time.Since(saved).Milliseconds(), time.Since(frozen).Milliseconds(), got.Milliseconds())
	r.pub.signal(t, syscall.SIGCONT)
	r.close(r.sur)
	r.await("the save after the wake", 30*time.Second)
	r.check("frozen_in_its_write", r.sur)
}

func (r *zzRig) rereads() (told int, newest int64) {
	r.t.Helper()
	if err := r.pair.database.Pool.QueryRow(r.t.Context(), `select count(*), coalesce(max((payload->>'rank_revision')::bigint), 0) from events
		where project_key = $1 and type = 'project.updated' and payload->'changed' = '["rank_order"]'::jsonb
		  and jsonb_typeof(payload->'rank_order') is distinct from 'object'`, r.project).Scan(&told, &newest); err != nil {
		r.t.Fatal(err)
	}
	return told, newest
}

func (r *zzRig) wakes(projects ...string) (below, zero, above int) {
	r.t.Helper()
	if err := r.pair.database.Pool.QueryRow(r.t.Context(), `select count(*) filter (where writer < 0), count(*) filter (where writer = 0), count(*) filter (where writer > 0)
		from delivery_rank_order_wakes where project_key = any($1)`, projects).Scan(&below, &zero, &above); err != nil {
		r.t.Fatal(err)
	}
	return below, zero, above
}

// A project's visibility switches, and the publisher dies while the row of the switch waits, or while it tells the linked project.
func TestZZPublisherKilledAtASwitch(t *testing.T) {
	const limit = 10 * time.Second
	for _, mode := range []string{"switch_no_kill", "switch_row_waits", "switch_reread_in_its_write"} {
		for round := range 3 {
			t.Run(fmt.Sprintf("%s_%d", mode, round), func(t *testing.T) {
				r := zzStart(t, zzSize())
				other := uniqueProjectKey(t, "ZZS")
				r.sur.createProject(t, other, "Switched "+other)
				blocker, _ := r.sur.createIssueIn(t, other, "Blocks", "")
				r.exec(`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, r.project+"-1001", blocker)
				settled := time.Now()
				for time.Since(settled) < 20*time.Second {
					if below, zero, above := r.wakes(r.project, other); below+zero+above == 0 {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				time.Sleep(300 * time.Millisecond)
				before, oldest := r.rereads()
				hide := func() time.Time {
					r.exec(`update projects set visibility = 'private' where key = $1`, other)
					return time.Now()
				}
				var switched, killed time.Time
				kill := func() {
					killed = r.pub.signal(t, syscall.SIGKILL)
					r.pub.WaitExit(t, "SIGKILL")
				}
				switch mode {
				case "switch_no_kill":
					switched = hide()
				case "switch_row_waits":
					r.pub.signal(t, syscall.SIGSTOP)
					switched = hide()
					below, zero, above := r.wakes(r.project, other)
					t.Logf("ZZKILL %s rows at the kill: below=%d zero=%d above=%d", mode, below, zero, above)
					if below == 0 {
						t.Fatal("ZZBAD no row of the switch waits behind the frozen publisher")
					}
					kill()
				case "switch_reread_in_its_write":
					gate := shutEventsGate(t, r.pair.database, `
						create trigger events_gate before insert on events for each row
						when (new.type = 'project.updated' and new.payload->'changed' = '["rank_order"]'::jsonb
							and jsonb_typeof(new.payload->'rank_order') is distinct from 'object')`)
					switched = hide()
					gate.await(t, "the publisher's reread at the gate", func(n int) bool { return n != 0 })
					below, zero, above := r.wakes(r.project, other)
					t.Logf("ZZKILL %s rows at the kill: below=%d zero=%d above=%d", mode, below, zero, above)
					if zero == 0 {
						t.Error("ZZBAD no row of the linked project waits at the gate")
					}
					kill()
					gate.open(t)
				}
				told, newest := r.rereads()
				for time.Since(switched) < 3*limit && told == before {
					time.Sleep(20 * time.Millisecond)
					told, newest = r.rereads()
				}
				fromSwitch, fromKill := time.Since(switched), time.Duration(0)
				if !killed.IsZero() {
					fromKill = time.Since(killed)
				}
				t.Logf("ZZKILL %s round=%d told=%d event_after_switch_ms=%d after_kill_ms=%d", mode, round, told-before, fromSwitch.Milliseconds(), fromKill.Milliseconds())
				if told == before || fromSwitch > limit {
					t.Errorf("ZZLATE %s: the linked project was told %d times after %s", mode, told-before, fromSwitch)
				}
				if newest <= oldest {
					t.Errorf("ZZBAD %s: the reread names revision %d after %d", mode, newest, oldest)
				}
				again := r.close(r.sur)
				r.await(mode+" the next save", limit)
				t.Logf("ZZNEXT %s the_next_event_after_ms=%d", mode, time.Since(again).Milliseconds())
				r.check(mode, r.sur)
				told, _ = r.rereads()
				below, zero, above := r.wakes(r.project, other)
				t.Logf("ZZCHECK %s told_in_all=%d rows left: below=%d zero=%d above=%d", mode, told-before, below, zero, above)
				if told != before+1 || below+zero+above != 0 {
					t.Errorf("ZZBAD %s: the linked project was told %d times, want once; %d rows are left", mode, told-before, below+zero+above)
				}
			})
		}
	}
}
