package oauth_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

func TestMeasureEndLost(t *testing.T) {
	ctx := context.Background()
	for _, tokens := range []int{20000, 60000} {
		d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
		f, key := newExchangeFixture(t, d.configure), newKey(t)
		d.keepsIn(f.fixture)
		if status, body := f.machineTrade(t, f.devBoxToken(t, key, person), project, key); status != 200 {
			t.Fatalf("the trade = %d %v", status, body)
		}
		exec := func(sql string, args ...any) {
			t.Helper()
			if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
				t.Fatalf("%.120s: %v", sql, err)
			}
		}
		people := tokens / 20
		load := func(table, columns, values, prefix string, n int) {
			conn, err := f.pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into %s (signature, request_id, expires_at, request%s)
				select encode(sha256(('%s'||i)::bytea), 'hex'), gen_random_uuid()::text, now() + interval '5 minutes' + random() * interval '55 minutes',
				jsonb_set(jsonb_set(jsonb_set(o.request::jsonb, '{session,extra,person}', to_jsonb('person-'||(i %% %d)||'@example.com')),
					'{session,extra,projects}', to_jsonb(case when i %% 20 = 7 then 'HOT' else 'PROJ'||(i %% %d %% 200) end)),
					'{session,extra,session}', to_jsonb(gen_random_uuid()::text))%s
				from (select * from oauth_access_tokens where request #>> '{session,extra,projects}' = '%s' limit 1) o, generate_series(1, %d) i`,
				table, columns, prefix, people, people, values, project, n)); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		load("oauth_narrowed_access_tokens", ", jwk_thumbprint", ", 'k'||i", "narrowed", tokens/10)
		load("oauth_access_tokens", ", signer_key_id", ", o.signer_key_id", "plain", tokens)
		exec(`vacuum analyze`)
		var version, buffers, size, text, live, hot string
		if err := f.pool.QueryRow(ctx, `select version(), current_setting('shared_buffers'), avg(pg_column_size(request))::int::text, avg(octet_length(request::text))::int::text,
			count(*)::text, (count(*) filter (where request #>> '{session,extra,projects}' = 'HOT'))::text from oauth_access_tokens`).Scan(&version, &buffers, &size, &text, &live, &hot); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("MEASURE tokens %d: rows %s, in HOT %s, people %d, request %s bytes stored, %s as text; %s, shared_buffers %s\n", tokens, live, hot, people, size, text, version, buffers)
		loss := func(l wire.AccessLoss) wire.AccessLoss { l.ID, l.RecordedAt = uuid.NewString(), time.Now(); return l }
		each := func(make func(i int) wire.AccessLoss) func() []wire.AccessLoss {
			return func() (losses []wire.AccessLoss) {
				for i := range 500 {
					losses = append(losses, loss(make(i)))
				}
				return losses
			}
		}
		for _, m := range []struct {
			name   string
			losses func() []wire.AccessLoss
		}{
			{"one person limited", func() []wire.AccessLoss { return []wire.AccessLoss{loss(wire.AccessLoss{Person: "person-3@example.com", Limited: true})} }},
			{"one person in one project", func() []wire.AccessLoss { return []wire.AccessLoss{loss(wire.AccessLoss{Person: "person-3@example.com", Project: "PROJ3"})} }},
			{"one project private", func() []wire.AccessLoss { return []wire.AccessLoss{loss(wire.AccessLoss{Project: "HOT"})} }},
			{"500 people in a project each", each(func(i int) wire.AccessLoss { return wire.AccessLoss{Person: fmt.Sprintf("person-%d@example.com", i), Project: fmt.Sprintf("PROJ%d", i%200)} })},
			{"500 people limited", each(func(i int) wire.AccessLoss { return wire.AccessLoss{Person: fmt.Sprintf("person-%d@example.com", i), Limited: true} })},
		} {
			var took []time.Duration
			var ended int64
			for range 10 {
				losses := m.losses()
				began := time.Now()
				if err := f.provider.EndLost(ctx, losses); err != nil {
					t.Fatalf("%s: %v", m.name, err)
				}
				took = append(took, time.Since(began))
				ended = 0
				for _, table := range []string{"oauth_access_tokens", "oauth_narrowed_access_tokens"} {
					tag, err := f.pool.Exec(ctx, `update `+table+` set active = true where not active`)
					if err != nil {
						t.Fatal(err)
					}
					ended += tag.RowsAffected()
				}
				exec(`delete from access_losses`)
				exec(`vacuum oauth_access_tokens, oauth_narrowed_access_tokens, access_losses`)
			}
			first := took[0]
			slices.Sort(took)
			fmt.Printf("MEASURE tokens %d, %s: median %s, worst %s, first %s, tokens ended %d\n", tokens, m.name, ((took[4] + took[5]) / 2).Round(time.Millisecond/10), took[9].Round(time.Millisecond/10), first.Round(time.Millisecond/10), ended)
		}
	}
}
