//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"
)

// A server of the version before this one runs beside a new one on one database. Saves go through both.
// After each save the newest event must carry the order that the project has.
func TestZZOldServerBesideNew(t *testing.T) {
	old := os.Getenv("ZZ_OLD_BINARY")
	if old == "" {
		t.Skip("no old binary")
	}
	const limit = 10 * time.Second
	for round := range 3 {
		t.Run(fmt.Sprintf("round_%d", round), func(t *testing.T) {
			dispatchSlots.reserve(t, 2)
			pair := newPair(t)
			if round == 1 {
				pair.binary = old
			}
			pair.a = pair.startProcess(t, nil)
			pair.binary = map[bool]string{true: "", false: old}[round == 1]
			pair.b = pair.startProcess(t, nil)
			names := map[*dispatchProcess]string{pair.a: "new", pair.b: "old"}
			if round == 1 {
				names = map[*dispatchProcess]string{pair.a: "old", pair.b: "new"}
			}
			r := &zzRig{t: t, pair: pair, project: uniqueProjectKey(t, "ZZT")}
			servers := []*dispatchProcess{pair.a, pair.b}
			pair.a.createProject(t, r.project, "Two builds "+r.project)
			var keys []string
			for i := range 8 {
				key, _ := servers[i%2].createIssueIn(t, r.project, fmt.Sprintf("Issue %d", i), "")
				keys = append(keys, key)
				servers[i%2].call(t, http.MethodPatch, "/api/v2/issues/"+key, `{"status":"todo"}`, http.StatusOK)
			}
			order := func() []string {
				var read struct {
					Keys []string `json:"keys"`
				}
				answer := pair.a.call(t, http.MethodGet, "/api/v2/projects/"+r.project+"/rank-order", "", http.StatusOK)
				if err := json.Unmarshal(answer, &read); err != nil {
					t.Fatal(err)
				}
				return read.Keys
			}
			newest := func() []string {
				events := zzOrders(t, pair.database, r.project)
				if len(events) == 0 {
					return nil
				}
				return events[len(events)-1].keys
			}
			draw := rand.New(rand.NewPCG(uint64(round), 5))
			stale, late, longest := map[string]int{}, 0, time.Duration(0)
			saves := map[string]int{}
			step := func(by *dispatchProcess, what, method, target, body string) {
				before := order()
				by.call(t, method, target, body, http.StatusOK)
				began := time.Now()
				saves[names[by]]++
				want := order()
				if slices.Equal(before, want) {
					return
				}
				if !slices.Equal(newest(), want) {
					stale[names[by]]++
				}
				for !slices.Equal(newest(), want) {
					if time.Since(began) > limit {
						late++
						t.Errorf("ZZBAD %s by the %s server: after %s the newest event has %v, the order is %v", what, names[by], limit, newest(), want)
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
				longest = max(longest, time.Since(began))
			}
			for n := range 40 {
				by := servers[draw.IntN(2)]
				key := keys[draw.IntN(len(keys))]
				switch draw.IntN(3) {
				case 0:
					step(by, "close", http.MethodPatch, "/api/v2/issues/"+key, `{"status":"done"}`)
					step(servers[draw.IntN(2)], "reopen", http.MethodPatch, "/api/v2/issues/"+key, `{"status":"todo"}`)
				case 1:
					peer := keys[draw.IntN(len(keys))]
					if peer != key {
						step(by, "move", http.MethodPatch, "/api/v1/issues/"+key, fmt.Sprintf(`{"rank":{"before":%q}}`, peer))
					}
				case 2:
					// away and back at once, through both servers
					now := order()
					if len(now) < 3 {
						continue
					}
					by.call(t, http.MethodPatch, "/api/v1/issues/"+now[2], fmt.Sprintf(`{"rank":{"before":%q}}`, now[0]), http.StatusOK)
					step(servers[(n+1)%2], "back", http.MethodPatch, "/api/v1/issues/"+now[2], fmt.Sprintf(`{"rank":{"after":%q}}`, now[1]))
				}
			}
			time.Sleep(3 * time.Second)
			events := zzOrders(t, pair.database, r.project)
			falling, actors := 0, map[string]int{}
			for i, one := range events {
				actors[one.actor]++
				if i > 0 && one.revision < events[i-1].revision {
					falling++
				}
			}
			right := slices.Equal(newest(), order())
			t.Logf("ZZTWO round=%d saves=%v events=%d by=%v stale_at_first=%v late=%d longest_ms=%d falling=%d newest_is_right=%t rows_left=%d",
				round, saves, len(events), actors, stale, late, longest.Milliseconds(), falling, right, r.waiting())
			if !right || falling > 0 || r.waiting() > 0 {
				t.Errorf("ZZBAD at the end: newest %v, order %v, falling %d, rows %d", newest(), order(), falling, r.waiting())
			}
		})
	}
}
