#!/usr/bin/env bash
# people-losscipher-plan.sh: the plan of the statement that hides kept answers, before and after point 2
f=packages/envoy/internal/cipher/oauthstore/zz_plan_test.go; cat > $f <<'X'
package oauthstore_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestZZPlans(t *testing.T) {
	_, pool := newStore(t)
	execute(t, pool, `insert into project_standing (person, project, visibility, visible, asked_at)
		select 'person-' || n % 100, 'P' || n / 100, 'public', true, now() from generate_series(0, 19999) n
		union all select '', 'P' || n, null, false, now() from generate_series(0, 9999) n`)
	execute(t, pool, `analyze project_standing`)
	older := strings.NewReplacer("(visible or visibility is null)", "visible", "(loss.person in (kept.person, '') or kept.visibility is null)", "loss.person in (kept.person, '')",
		"visibility = coalesce(kept.visibility, 'private'), ", "").Replace(oauthstore.HideLostProjects)
	if older == oauthstore.HideLostProjects {
		t.Fatal("the older statement is the same")
	}
	for _, loss := range [][2]string{{"", "P7"}, {"person-7", "P7"}, {"person-7", ""}} {
		for name, statement := range map[string]string{"before": older, "after": oauthstore.HideLostProjects} {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			execute(t, tx, oauthstore.LossPlans)
			rows, err := tx.Query(t.Context(), `explain (analyze, buffers) `+statement, []string{loss[0]}, []string{loss[1]})
			if err != nil {
				t.Fatal(err)
			}
			var plan []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, line)
			}
			if rows.Err() != nil {
				t.Fatal(rows.Err())
			}
			t.Logf("PLAN %s, loss %q:\n%s", name, loss, strings.Join(plan, "\n"))
			_ = tx.Rollback(context.WithoutCancel(t.Context()))
		}
	}
}
X
go -C packages/envoy test -tags testhooks -count=1 -run "^TestZZPlans$" -v ./internal/cipher/oauthstore/ 2>&1 | cut -c1-260; rm -f $f
