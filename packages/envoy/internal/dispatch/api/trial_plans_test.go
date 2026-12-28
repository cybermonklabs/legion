package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTrialPlansOfTheOneTripStatements(t *testing.T) {
	ctx := testwait.Context(t)
	database, corpus := openRoundTripCorpus(t, 1000)
	names, _ := roundTripStatementNames(t, asof.Cut{})
	rig := newReadWireRig(t, database, 2, testServerOptions{})
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	type reading struct {
		blocks         int
		planning, exec float64
	}
	explain := func(tx pgx.Tx, execute string) (reading, error) {
		var raw string
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+execute, pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
			return reading{}, err
		}
		var plans []struct {
			Plan struct {
				Hit  int `json:"Shared Hit Blocks"`
				Read int `json:"Shared Read Blocks"`
			} `json:"Plan"`
			Planning  float64 `json:"Planning Time"`
			Execution float64 `json:"Execution Time"`
		}
		if err := json.Unmarshal([]byte(raw), &plans); err != nil {
			return reading{}, err
		}
		return reading{plans[0].Plan.Hit + plans[0].Plan.Read, plans[0].Planning, plans[0].Execution}, nil
	}
	t.Logf("PLAN\troute\tstatement\tcustom_blocks\tcustom_plan_ms\tcustom_exec_ms\tgeneric_blocks\tgeneric_plan_ms\tgeneric_exec_ms\tauto_generic_of_8")
	for _, row := range roundTripRoutes {
		target := row.target(corpus)
		rig.request(t, target, false)
		response, trips := rig.request(t, target, false)
		if response.Code != 200 {
			t.Errorf("%s answered %d", row.label(), response.Code)
			continue
		}
		for _, trip := range trips {
			for _, statement := range trip.Statements {
				name := names[statement.SQL]
				head := strings.ToLower(strings.TrimSpace(statement.SQL))
				if !strings.HasPrefix(head, "select") && !strings.HasPrefix(head, "with") || strings.HasPrefix(name, "store.") {
					continue
				}
				literals, ok := statement.TrialLiterals()
				if !ok {
					t.Logf("SKIPPED\t%s\t%s\tbinary parameters", row.label(), name)
					continue
				}
				described, err := conn.Prepare(ctx, "trial", statement.SQL)
				if err != nil {
					t.Errorf("%s: prepare %s: %v", row.label(), name, err)
					continue
				}
				for i, oid := range described.ParamOIDs {
					var kind string
					if err := conn.QueryRow(ctx, "select format_type($1::oid, null)", oid).Scan(&kind); err != nil {
						t.Fatal(err)
					}
					literals[i] += "::" + kind
				}
				execute := "execute trial"
				if len(literals) != 0 {
					execute += "(" + strings.Join(literals, ", ") + ")"
				}
				var best [2]reading
				var failed error
				var generic int
				for i, mode := range []string{"force_custom_plan", "force_generic_plan", "auto"} {
					tx, err := conn.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := tx.Exec(ctx, "set local plan_cache_mode = "+mode); err != nil {
						t.Fatal(err)
					}
					laps := 4
					if mode == "auto" {
						laps = 8
						if _, err := tx.Exec(ctx, "deallocate trial"); err != nil {
							t.Fatal(err)
						}
						if _, err := tx.Conn().Prepare(ctx, "trial_auto", statement.SQL); err != nil {
							t.Fatal(err)
						}
						execute = strings.Replace(execute, "execute trial", "execute trial_auto", 1)
					}
					for lap := range laps {
						got, err := explain(tx, execute)
						if err != nil {
							failed = err
							break
						}
						if i == 2 {
							continue
						}
						if lap == 0 {
							best[i] = got
						}
						best[i].blocks = got.blocks
						best[i].exec = min(best[i].exec, got.exec)
						if i == 0 {
							best[i].planning = min(best[i].planning, got.planning)
						}
					}
					if failed == nil && mode == "auto" {
						if err := tx.QueryRow(ctx, "select generic_plans from pg_prepared_statements where name = 'trial_auto'").Scan(&generic); err != nil {
							t.Fatal(err)
						}
					}
					if err := tx.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if failed != nil {
						break
					}
				}
				if err := conn.DeallocateAll(ctx); err != nil {
					t.Fatal(err)
				}
				if failed != nil {
					t.Errorf("%s: explain %s: %v", row.label(), name, failed)
					continue
				}
				t.Logf("PLAN\t%s\t%s\t%d\t%.3f\t%.3f\t%d\t%.3f\t%.3f\t%d", row.label(), name, best[0].blocks, best[0].planning, best[0].exec,
					best[1].blocks, best[1].planning, best[1].exec, generic)
			}
		}
	}
}
