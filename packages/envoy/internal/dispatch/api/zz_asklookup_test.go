package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var zzLookups = []string{"joined, as at the head", "document looked up", "document and issue looked up"}

func TestZZAskLookup(t *testing.T) {
	database, place := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	handler, capture := w.capturing()
	conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	var targets []zzTarget
	for _, target := range place.Finish {
		if strings.Contains(target.Target, "/asks/open") {
			targets = append(targets, target)
		}
	}
	path := func(target zzTarget, at zzPlaceTime) string {
		return strings.ReplaceAll(target.Target, "THREE_DAYS_BEFORE", url.QueryEscape(at.At.UTC().Add(-72*time.Hour).Format(time.RFC3339)))
	}
	measure := func(when string, times []zzPlaceTime) {
		fmt.Println("ZZSIZE", when, w.texts(`select format('%s asks, %s of them on a document, %s issues, %s artifacts', (select count(*) from public.asks), (select count(*) from public.asks where artifact_id is not null), (select count(*) from public.issues), (select count(*) from public.artifacts))`)[0])
		for _, target := range targets {
			for _, at := range times {
				for mode, name := range zzLookups {
					asof.ZZAskLookup.Store(int32(mode))
					took := []float64{}
					for turn := range 21 {
						one, _ := w.ask(handler, path(target, at), at.At)
						if turn > 0 {
							took = append(took, zzMS(one))
						}
					}
					sort.Float64s(took)
					capture.take()
					w.ask(handler, path(target, at), at.At)
					statements := capture.take()
					w.explain(conn, statements)
					var execution, temp, blocks, read float64
					for _, plan := range w.explain(conn, statements) {
						var explained []struct {
							Plan map[string]any `json:"Plan"`
						}
						if err := json.Unmarshal(plan.raw, &explained); err != nil {
							t.Fatal(err)
						}
						written, _ := explained[0].Plan["Temp Written Blocks"].(float64)
						missed, _ := explained[0].Plan["Shared Read Blocks"].(float64)
						execution, temp, blocks, read = execution+plan.execution, temp+written, blocks+plan.buffers, read+missed
					}
					fmt.Printf("ZZLOOKUP %s | %s, %s | %-28s | median %.0f, 19th %.0f, slowest %.0f ms | execution %.0f ms, %.0f temp blocks written, %.0f shared blocks, %.0f of them read\n",
						when, target.Name, at.Name, name, took[10], took[18], took[19], execution, temp, blocks, read)
				}
			}
		}
	}
	measure("as built", place.Times)

	pairs, different, statuses := 0, 0, map[string]int{}
	compare := func() {
		for _, target := range append(append([]zzTarget{}, targets...), place.Others...) {
			if !strings.Contains(target.Target, "/asks/open") {
				continue
			}
			for _, at := range place.Times {
				asof.ZZAskLookup.Store(0)
				_, want := w.ask(handler, path(target, at), at.At)
				statuses[want[:3]]++
				for mode := 1; mode < len(zzLookups); mode++ {
					asof.ZZAskLookup.Store(int32(mode))
					_, got := w.ask(handler, path(target, at), at.At)
					pairs++
					if got != want {
						different++
						fmt.Printf("ZZDIFFERENT %s, %s, %s: %d and %d bytes\n", target.Name, at.Name, zzLookups[mode], len(want), len(got))
					}
				}
			}
		}
	}
	compare()
	fmt.Printf("ZZPAIRS %d answers compared with the head's, %d differ, statuses %v\n", pairs, different, statuses)

	w.exec("alter table public.artifacts disable trigger user")
	w.exec(`insert into public.artifacts (issue_key, slug, name, kind, created_by, created_at, project_key)
		select issue_key, slug || '-' || g, name, kind, created_by, created_at, project_key from public.artifacts, generate_series(1, 4) g where session_id is null`)
	w.exec("alter table public.artifacts enable trigger user")
	w.exec("vacuum analyze public.artifacts")
	measure("artifacts times five", place.Times[:1])

	if os.Getenv("ZZ_PRESSURE") == "" {
		return
	}
	loading, stop := context.WithCancel(t.Context())
	var running sync.WaitGroup
	var loads atomic.Int64
	defer func() { stop(); running.Wait() }()
	for index := range 4 {
		writer, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Exec(t.Context(), fmt.Sprintf("set synchronous_commit = on; set statement_timeout = 0; create table public.zz_load_%d (id bigint, body text)", index)); err != nil {
			t.Fatal(err)
		}
		running.Go(func() {
			defer func() { _ = writer.Close(context.Background()) }()
			for loading.Err() == nil {
				statement := fmt.Sprintf("insert into public.zz_load_%d select g, repeat(md5(g::text), 40) from generate_series(1, 100000) g; truncate public.zz_load_%d", index, index)
				if index == 3 {
					statement = "checkpoint"
				}
				if _, err := writer.Exec(loading, statement); err != nil {
					if loading.Err() == nil {
						fmt.Println("ZZNOTE a writer stopped:", err)
					}
					return
				}
				loads.Add(1)
			}
		})
	}
	time.Sleep(10 * time.Second)
	at := place.Times[0]
	for round := range 8 {
		for _, target := range targets[:min(2, len(targets))] {
			for step := range zzLookups {
				mode := (step + round) % len(zzLookups)
				asof.ZZAskLookup.Store(int32(mode))
				took := []float64{}
				for range 20 {
					one, _ := w.ask(handler, path(target, at), at.At)
					took = append(took, zzMS(one))
				}
				sort.Float64s(took)
				fmt.Printf("ZZPRESSURE round %d | %s | %-28s | median %.0f, 19th %.0f, slowest %.0f ms\n", round, target.Name, zzLookups[mode], took[10], took[18], took[19])
			}
		}
	}
	fmt.Println("ZZPRESSURE writes made by the load:", loads.Load())
	asof.ZZAskLookup.Store(0)
}
