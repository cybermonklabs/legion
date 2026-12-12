package api

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheTupleRepairReadsItsIndexes(t *testing.T) {
	t.Parallel()
	w := newRuleProjectFillWorld(t, storetest.Open(t))
	w.project("ACME")
	id := "00000000-0000-4000-8000-000000000091"
	node, _ := graphstore.CommentFacts(nil, id, copiedProjectActor, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), graphstore.NoEvent, "", "", "", nil)
	copiedProjectNode(t, w, node)
	w.exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'issue', 'ACME-' || n, 'mentions', 'issue', 'ACME-' || (n+1), '2026-01-01', '{}', 0, true
		from generate_series(1, 10000) n`)
	w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'comment_block', 'comment/unheld-' || n || '#b', 'block', 'project', 'live', '{}', '2026-01-01', '{}', 0
		from generate_series(1, 10000) n`)
	var seqs []int64
	for _, end := range []struct{ kind, id string }{
		{"comment", id},
		{"comment_block", "comment/" + id + "#b"},
		{"ask_block", "comment/" + id + "#b"},
		{"message_block", "comment/" + id + "/extra#b"},
	} {
		if end.kind != "comment" {
			w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ($1, $2, 'block', 'project', 'live', '{}', '2026-01-01', '{}', 0)`, end.kind, end.id)
		}
		seqs = append(seqs, copiedProjectTuple(t, w, end.kind, end.id, "issue", "ACME-404"))
		seqs = append(seqs, copiedProjectTuple(t, w, "issue", "ACME-404", end.kind, end.id))
	}
	w.exec(`analyze graph_tuples`)
	w.exec(`analyze graph_nodes`)
	probe := &relationProbe{shadowsFirst: regexp.MustCompile(`update graph_tuples|update graph_nodes child`)}
	pool := storetest.Traced(t, w.database.Pool, probe, nil)
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := graphstore.FillScopes(t.Context(), tx, []graphstore.Scope{{Kind: "comment", ID: id, Project: "ACME"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, seq := range seqs {
		if got := w.text(`select case when from_kind = 'issue' then to_rule_project else from_rule_project end
			from graph_tuples where seq = $1`, seq); got != "ACME" {
			t.Errorf("the scope fill left tuple %d at %q", seq, got)
		}
	}
	if wrong := w.number(`select count(*) from graph_nodes where kind in ('comment_block', 'ask_block', 'message_block')
		and split_part(split_part(id, '#', 1), '/', 2) = $1 and rule_project is distinct from 'ACME'`, id); wrong != 0 {
		t.Fatalf("the scope fill left %d stored item-block nodes unrepaired", wrong)
	}
	statements := map[string]probedStatement{}
	for _, sent := range probe.recorded() {
		switch {
		case strings.Contains(sent.sql, "update graph_tuples"):
			statements["tuples"] = sent
		case strings.Contains(sent.sql, "update graph_nodes child"):
			statements["stored_blocks"] = sent
		}
	}
	for _, subject := range []string{"tuples", "stored_blocks"} {
		statement, found := statements[subject]
		if !found {
			t.Fatalf("the real scope fill sent no %s repair", subject)
		}
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			t.Run(subject+"/"+mode, func(t *testing.T) {
				tx := copiedProjectTx(t, w.database)
				defer tx.Rollback(context.Background())
				copiedProjectExec(t, tx, `set local plan_cache_mode = `+mode)
				name := "project_repair_" + subject + "_" + mode
				copiedProjectExec(t, tx, `prepare `+name+` (text[], text[], text[], text[]) as `+statement.sql)
				rows, err := tx.Query(t.Context(), `explain (costs off) execute `+name+` (array['comment'], array['`+id+`'], array['ACME'], array[null]::text[])`)
				if err != nil {
					t.Fatal(err)
				}
				var lines []string
				for rows.Next() {
					var line string
					if err := rows.Scan(&line); err != nil {
						rows.Close()
						t.Fatal(err)
					}
					lines = append(lines, line)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				rows.Close()
				plan := strings.Join(lines, "\n")
				t.Log(plan)
				indexes := []string{"graph_nodes_rule_project_owner"}
				if subject == "tuples" {
					indexes = []string{"graph_tuples_as_of_out", "graph_tuples_as_of_in", "graph_tuples_from_block_owner", "graph_tuples_to_block_owner"}
					if err := copiedProjectNoSequentialTupleScan(plan); err != nil {
						t.Fatal(err)
					}
				} else if strings.Contains(plan, "Seq Scan on graph_nodes child") {
					t.Fatal("the stored item-block repair scans all graph nodes")
				}
				for _, index := range indexes {
					if !strings.Contains(plan, index) {
						t.Errorf("%s under %s does not use %s", subject, mode, index)
					}
				}
				copiedProjectExec(t, tx, `deallocate `+name)
			})
		}
	}
	t.Run("a_whole_log_repair_is_rejected", func(t *testing.T) {
		rows, err := w.database.Pool.Query(t.Context(), `explain (costs off) select seq from graph_tuples`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := copiedProjectNoSequentialTupleScan(strings.Join(lines, "\n")); err == nil {
			t.Fatal("the control's actual full-log scan was accepted")
		}
	})
}
