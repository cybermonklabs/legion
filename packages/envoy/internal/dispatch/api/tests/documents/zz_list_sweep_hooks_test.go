//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type zzNode struct {
	Type    string   `json:"Node Type"`
	Rel     string   `json:"Relation Name"`
	Alias   string   `json:"Alias"`
	Index   string   `json:"Index Name"`
	Loops   float64  `json:"Actual Loops"`
	Rows    float64  `json:"Actual Rows"`
	Filter  float64  `json:"Rows Removed by Filter"`
	Join    float64  `json:"Rows Removed by Join Filter"`
	Recheck float64  `json:"Rows Removed by Index Recheck"`
	Plans   []zzNode `json:"Plans"`
}

type zzSweep struct {
	mu   sync.Mutex
	step string
	seen map[string]float64
	read int
}

func zzWork(n zzNode, worst *zzNode, most *float64) float64 {
	own := n.Loops * (n.Rows + n.Filter + n.Join + n.Recheck)
	if own > *most {
		*most, *worst = own, n
	}
	total := own
	for _, child := range n.Plans {
		total += zzWork(child, worst, most)
	}
	return total
}

func (z *zzSweep) notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
	_, body, found := strings.Cut(notice.Message, " plan:\n")
	if !found {
		return
	}
	var plan struct {
		Query string `json:"Query Text"`
		Plan  zzNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(body), &plan); err != nil {
		fmt.Printf("SWEEP-UNREAD %v\n", err)
		return
	}
	var worst zzNode
	var most float64
	work := zzWork(plan.Plan, &worst, &most)
	z.mu.Lock()
	defer z.mu.Unlock()
	z.read++
	words := strings.Join(strings.Fields(plan.Query), " ")
	key := words[:min(200, len(words))]
	if work < 60000 || z.seen[key] >= work*0.9 {
		return
	}
	z.seen[key] = work
	fmt.Printf("SWEEP step=%q work=%.0f list=%t worst=%s/%s/%s loops=%.0f rows=%.1f removed-by-join=%.0f removed-by-filter=%.0f | %s\n",
		z.step, work, strings.Contains(plan.Query, "unnest("), worst.Type, worst.Rel+worst.Alias, worst.Index, worst.Loops, worst.Rows, worst.Join, worst.Filter,
		words[:min(420, len(words))])
}

func (z *zzSweep) begins(step string) {
	z.mu.Lock()
	defer z.mu.Unlock()
	fmt.Printf("STEP %q; %d plans were read before\n", step, z.read)
	z.step, z.seen = step, map[string]float64{}
}

func TestZZEachListStatementUnderTheGeneralPlan(t *testing.T) {
	for _, analysed := range []bool{false, true} {
		t.Run(fmt.Sprintf("analysed=%t", analysed), func(t *testing.T) {
			database := storetest.Open(t)
			plain := newEditServer(t, database, nil)
			if analysed {
				issue := plain.issue(t, "The issue of the short documents")
				for number := range 250 {
					var body strings.Builder
					for line := range 8 {
						fmt.Fprintf(&body, "Short paragraph %d of document %d, see dispatch://EDIT-%d.\n\n", line, number, number*7+line)
					}
					apitest.UploadDocument(t, plain.handler, "/api/v1/issues/"+issue, fmt.Sprintf("short-%d.md", number), body.String())
				}
				plain.index(t)
			}
			issue := plain.issue(t, "The issue of the long document")
			if analysed {
				apitest.SeedExec(t, database, "one row expected for each id", `
					do $state$ declare c record; begin
						for c in select format('alter table public.%I alter column %I set (%s = -1)', r.relname, a.attname,
								case when r.relkind = 'p' then 'n_distinct_inherited' else 'n_distinct' end) as statement
							from pg_class r join pg_attribute a on a.attrelid = r.oid
							where r.relnamespace = 'public'::regnamespace and r.relkind in ('r', 'p') and not r.relispartition
							  and a.attnum > 0 and not a.attisdropped and a.attname ~ '(^|_)(id|key|address|node)$'
						loop execute c.statement; end loop;
					end $state$`)
				apitest.SeedExec(t, database, "statistics", "analyze")
			}
			sweep := &zzSweep{seen: map[string]float64{}}
			watched := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
				config.ConnConfig.OnNotice = sweep.notice
				connected := config.AfterConnect
				config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
					if connected != nil {
						if err := connected(ctx, conn); err != nil {
							return err
						}
					}
					for _, statement := range []string{
						"load 'auto_explain'", "set auto_explain.log_min_duration = 0", "set auto_explain.log_analyze = on",
						"set auto_explain.log_timing = off", "set auto_explain.log_format = json", "set auto_explain.log_nested_statements = on",
						"set auto_explain.log_parameter_max_length = 0", "set auto_explain.log_level = notice",
					} {
						if _, err := conn.Exec(ctx, statement); err != nil {
							return fmt.Errorf("%s: %w", statement, err)
						}
					}
					return nil
				}
			})
			zzScenario(t, sweep, watched, issue)
		})
	}
}

func zzScenario(t *testing.T, sweep *zzSweep, database *store.Store, issue string) {
	const blocks = 3000
	server := newEditServer(t, database, nil)
	document := func(words string, count, targets int) string {
		var body strings.Builder
		for number := range count {
			fmt.Fprintf(&body, "%s paragraph number%dx, see dispatch://EDIT-%d.\n\n", words, number, targets+number)
		}
		return body.String()
	}
	owner := "/api/v1/issues/" + issue
	id := ""
	for _, version := range []struct {
		step, text string
	}{
		{"upload 1: 3000 new blocks and mentions", document("First", blocks, 1)},
		{"upload 2: each block reworded, the same mentions", document("Second", blocks, 1)},
		{"upload 3: each block reworded, all mentions others", document("Third", blocks, 5001)},
		{"upload 4: the blocks as they are, all mentions others", document("Third", blocks, 1)},
	} {
		sweep.begins(version.step)
		id = apitest.UploadDocument(t, server.handler, owner, "long.md", version.text).Artifact.ID
		sweep.begins("the pass after " + version.step)
		server.index(t)
	}
	edited := editedDocument{issue: issue, id: id}
	for number, words := range []string{"First", "Second"} {
		sweep.begins(fmt.Sprintf("edit %d of one block", number+1))
		if err := server.send(t, context.Background(), edited, []model.EditOp{{
			Op: "replace", Find: fmt.Sprintf("Third paragraph number%dx", 100+number), With: words + " again",
		}}, nil); err != nil {
			t.Errorf("edit one block: %v", err)
		}
	}
	sweep.begins("one edit of 400 blocks")
	var ops []model.EditOp
	for number := range 400 {
		ops = append(ops, model.EditOp{Op: "replace", Find: fmt.Sprintf("Third paragraph number%dx", 200+number), With: fmt.Sprintf("Edited dispatch://EDIT-%d", 9000+number)})
	}
	if err := server.send(t, context.Background(), edited, ops, nil); err != nil {
		t.Errorf("edit 400 blocks: %v", err)
	}
	sweep.begins("the pass after the edits")
	server.index(t)
	sweep.begins("a named version")
	named := apitest.DispatchRequest(t, server.handler, http.MethodPost, "/api/v1/artifacts/"+id+"/versions", map[string]any{"summary": "A named version"}, "alice")
	fmt.Printf("NAMED %d %.200s\n", named.Code, named.Body.String())
	sweep.begins("upload 5: ten blocks are left")
	apitest.UploadDocument(t, server.handler, owner, "long.md", document("Third", 10, 1))
	sweep.begins("the pass after upload 5")
	server.index(t)

	sweep.begins("a comment with 1500 mentions")
	made := apitest.DispatchRequest(t, server.handler, http.MethodPost, owner+"/comments", map[string]any{"body": document("Said", 1500, 1)}, "alice")
	if made.Code != http.StatusCreated {
		t.Fatalf("comment: %d %.300s", made.Code, made.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, made)
	for number, body := range []string{document("Said again", 1500, 1), document("Said again", 1500, 3001), document("Said", 5, 1)} {
		sweep.begins(fmt.Sprintf("edit %d of the comment", number+1))
		changed := apitest.DispatchRequest(t, server.handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": body}, "alice")
		if changed.Code != http.StatusOK {
			t.Fatalf("edit the comment: %d %.300s", changed.Code, changed.Body.String())
		}
	}
	sweep.begins("done")
}
