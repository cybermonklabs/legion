#!/usr/bin/env bash
# people-pool-measure.sh: what each statement of a sign-in reads by a plan kept from a small table, by the settings of its connection
cd packages/envoy || exit 1
cat > internal/cipher/logindb/zz_measure_test.go <<'EOF'
package logindb_test

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const many = 20000

var fills = []string{
	`insert into session_paths (session, path, link, set_at, used_at, programs) select '%[1]s'||i, 'legacy', repeat('ab', 32), now(), now(), '{legacy}' from generate_series(1,%[2]d) i`,
	`insert into session_path_changes (session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by) select '%[1]s'||i, 1, md5('%[1]s'||i), 'native', 'legacy', repeat('ab', 32), now(), now(), 'x' from generate_series(1,%[2]d) i`,
	`insert into session_lists (session, id, access, projects, identity, ends_at) select '%[1]s'||i, repeat('ab', 32), 'all', '{a}', 'person:a', now() + interval '1 hour' from generate_series(1,%[2]d) i`,
	`insert into oauth_access_tokens (signature, request_id, request, expires_at) select '%[1]s'||i, '%[1]s'||i, '{}', now() + interval '1 hour' from generate_series(1,%[2]d) i`,
	`insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint) select 'n%[1]s'||i, '%[1]s'||i, '{}', now() + interval '1 hour', 'k' from generate_series(1,%[2]d) i`,
	`insert into person_standing (person, held, answered_at) select '%[1]s'||i, false, now() from generate_series(1,%[2]d) i`,
	`insert into person_member_kind (person, member_kind, as_of) select '%[1]s'||i, 'full', now() from generate_series(1,%[2]d) i`,
}

var tables = []string{"session_paths", "session_path_changes", "session_lists", "oauth_access_tokens", "oauth_narrowed_access_tokens", "person_standing", "person_member_kind", "nats_hold"}

var nodes = regexp.MustCompile(`(?:^|->\s+)([A-Z][A-Za-z ]+(?: using \w+)?(?: on \w+)?)`)

func shape(plan string) string {
	var parts []string
	for _, line := range strings.Split(plan, "\n") {
		if m := nodes.FindStringSubmatch(strings.TrimSpace(line)); m != nil && !strings.Contains(line, "Query Text") && strings.Contains(line, "cost=") {
			parts = append(parts, strings.TrimSpace(m[1]))
		}
	}
	return strings.Join(parts, " > ")
}

func TestMeasureLoginsCleanUps(t *testing.T) {
	const backlog = 43400
	statements := []struct{ what, fill, sql string }{
		{"cuts as in the cut", `insert into nats_cuts (kind, record, cause, finished_at) select 'token', '%[1]s'||i, 'x', %[2]s from generate_series(1,%[3]d) i`,
			`delete from nats_cuts where number in (select number from nats_cuts
				where finished_at <= clock_timestamp() - interval '1 day' and kind in ('token', 'path') order by finished_at limit $1)`},
		{"lists as on main", `insert into session_lists (session, id, access, projects, identity, ends_at) select '%[1]s'||i, 'x', 'all', '{a}', 'p', coalesce(%[2]s, now() + interval '1 day') from generate_series(1,%[3]d) i`,
			`delete from session_lists where session in (select session from session_lists
				where ends_at <= clock_timestamp() order by ends_at limit $1) and ends_at <= clock_timestamp()`},
		{"paths as on main", `insert into session_paths (session, path, link, set_at, used_at) select '%[1]s'||i, 'legacy', 'x', now(), coalesce(%[2]s, now()) from generate_series(1,%[3]d) i`,
			`delete from session_paths p where p.session in (select p.session from session_paths p
				where not (p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '33 days') order by p.used_at limit $1) and not (p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '33 days')`},
		{"cuts materialized", "", `with spent as materialized (select number from nats_cuts
				where finished_at <= clock_timestamp() - interval '1 day' and kind in ('token', 'path') order by finished_at limit $1 for update skip locked)
				delete from nats_cuts t using spent where t.number = spent.number`},
		{"lists materialized", "", `with spent as materialized (select session from session_lists
				where ends_at <= clock_timestamp() order by ends_at limit $1 for update skip locked)
				delete from session_lists t using spent where t.session = spent.session`},
		{"paths materialized", "", `with spent as materialized (select p.session from session_paths p
				where not (p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '33 days') order by p.used_at limit $1 for update skip locked)
				delete from session_paths t using spent where t.session = spent.session`},
	}
	for i := range 3 {
		statements[i+3].fill = statements[i].fill
	}
	for _, x := range statements {
		for _, mode := range []string{"named", "unnamed", "named, no seqscan", "unnamed, no seqscan"} {
			for _, few := range []int{0, 1, 2, 20} {
				t.Run(fmt.Sprintf("%s/%s/%d", x.what, mode, few), func(t *testing.T) {
					ctx := t.Context()
					conn, err := pgx.Connect(ctx, storetest.URL(t))
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close(context.Background())
					do := func(sql string) {
						t.Helper()
						if _, err := conn.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol); err != nil {
							t.Fatalf("%s: %v", sql, err)
						}
					}
					do(`create table if not exists nats_cuts (number bigint generated always as identity primary key, kind text not null, record text not null, cause text not null,
						session text collate "C", found_at timestamptz, finished_at timestamptz);
						create index if not exists nats_cuts_open on nats_cuts (number) where finished_at is null;
						create index if not exists nats_cuts_open_paths on nats_cuts (session, number) where finished_at is null and session is not null;
						create index if not exists nats_cuts_swept on nats_cuts (finished_at) where finished_at is not null and kind in ('token', 'path')`)
					for _, table := range []string{"nats_cuts", "session_lists", "session_paths"} {
						do(`alter table ` + table + ` set (autovacuum_enabled = false)`)
					}
					if strings.Contains(mode, "no seqscan") {
						do(`set enable_seqscan = off`)
					}
					do(fmt.Sprintf(x.fill, "few", "null::timestamptz", few))
					do(`analyze nats_cuts, session_lists, session_paths`)
					args := []any{1000}
					if strings.HasPrefix(mode, "unnamed") {
						args = []any{pgx.QueryExecModeExec, 1000}
					}
					for range 7 {
						if _, err := conn.Exec(ctx, x.sql, args...); err != nil {
							t.Fatal(err)
						}
					}
					do(fmt.Sprintf(x.fill, "gone", "now() - interval '40 days'", backlog))
					do(`set statement_timeout = '30s'`)
					began := time.Now()
					tag, err := conn.Exec(ctx, x.sql, args...)
					fmt.Printf("C|%s|%s|from %d rows|%.3f s|deleted %d|%v\n", x.what, mode, few, time.Since(began).Seconds(), tag.RowsAffected(), err)
				})
			}
		}
	}
}

func TestMeasureHowSlowThePathsReadGets(t *testing.T) {
	const readers, each = 16, 40
	ctx := t.Context()
	url := storetest.URL(t)
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	var schema, version string
	if err := admin.QueryRow(ctx, `select current_schema(), version()`).Scan(&schema, &version); err != nil {
		t.Fatal(err)
	}
	fmt.Println("R|" + version)
	do := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	do(`alter table session_paths set (autovacuum_enabled = false)`)
	do(fmt.Sprintf(fills[0], "few", 3))
	do(`analyze session_paths, session_path_changes`)
	pools := map[string]*pgxpool.Pool{}
	for _, name := range []string{"kept from 3 rows", "no seqscan"} {
		config, err := pgxpool.ParseConfig(url)
		if err != nil {
			t.Fatal(err)
		}
		config.MaxConns, config.MinConns = readers, readers
		if name == "no seqscan" {
			config.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
		}
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		pools[name] = pool
		var warm sync.WaitGroup
		held := make(chan struct{})
		for range readers {
			warm.Go(func() {
				conn, err := pool.Acquire(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Release()
				for range 8 {
					var path string
					if err := conn.QueryRow(ctx, readOfTheMain, "few1").Scan(&path); err != nil {
						t.Error(err)
					}
				}
				<-held
			})
		}
		time.Sleep(3 * time.Second)
		close(held)
		warm.Wait()
	}
	filled := 0
	for _, rows := range []int{5000, 20000, 50000, 100000, 200000} {
		do(fmt.Sprintf(strings.Replace(fills[0], "generate_series(1,", fmt.Sprintf("generate_series(%d+1,", filled), 1), "many", rows))
		filled = rows
		for _, name := range []string{"kept from 3 rows", "no seqscan"} {
			var path string
			began := time.Now()
			for i := range 5 {
				if err := pools[name].QueryRow(ctx, readOfTheMain, fmt.Sprintf("many%d", i+1)).Scan(&path); err != nil {
					t.Fatal(err)
				}
			}
			alone := time.Since(began) / 5
			var mu sync.Mutex
			var all []time.Duration
			var reading sync.WaitGroup
			for r := range readers {
				reading.Go(func() {
					for i := range each {
						began := time.Now()
						var path string
						if err := pools[name].QueryRow(ctx, readOfTheMain, fmt.Sprintf("many%d", r*100+i+1)).Scan(&path); err != nil {
							t.Error(err)
							return
						}
						mu.Lock()
						all = append(all, time.Since(began))
						mu.Unlock()
					}
				})
			}
			reading.Wait()
			slices.Sort(all)
			fmt.Printf("R|%s|%d paths|alone %.2f ms|%d at once: half %.2f ms, slowest %.2f ms\n", name, rows, float64(alone.Microseconds())/1000, readers,
				float64(all[len(all)/2].Microseconds())/1000, float64(all[len(all)-1].Microseconds())/1000)
		}
	}
}

const readOfTheMain = `select p.path from session_paths p where p.session = $1 and (p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '33 days')
	and set_config('synchronous_commit', 'off', true) is not null for share`

func TestMeasureSideBySide(t *testing.T) {
	const tokenRead = `select a.request, a.active from oauth_access_tokens a where a.signature = $1
		union all
		select n.request, n.active and n.expires_at > now() and (n.subject_signature is null or exists (select 1 from oauth_access_tokens subject
			where subject.signature = n.subject_signature and subject.active and subject.expires_at > now())) from oauth_narrowed_access_tokens n where n.signature = $1`
	const heldRead = `select held, answered_at from person_standing where person = $1`
	for _, rows := range []int{20, 300, 3000, 20000} {
		t.Run(fmt.Sprint(rows), func(t *testing.T) {
			ctx := t.Context()
			url := storetest.URL(t)
			admin, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer admin.Close(context.Background())
			for _, fill := range fills {
				if _, err := admin.Exec(ctx, fmt.Sprintf(fill, "many", rows)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := admin.Exec(ctx, `analyze`); err != nil {
				t.Fatal(err)
			}
			var schema string
			if err := admin.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
				t.Fatal(err)
			}
			list := sessionlist.List{Access: "all", Projects: []string{"a"}, Identity: "person:a"}
			type side struct {
				name string
				run  func(session string) error
				took time.Duration
			}
			var sides []*side
			for _, setting := range []struct {
				name string
				set  map[string]string
			}{{"today", nil}, {"no seqscan", map[string]string{"enable_seqscan": "off"}}, {"custom plans", map[string]string{"plan_cache_mode": "force_custom_plan"}}} {
				config, err := pgxpool.ParseConfig(url)
				if err != nil {
					t.Fatal(err)
				}
				config.MaxConns = 1
				for k, v := range setting.set {
					config.ConnConfig.RuntimeParams[k] = v
				}
				pool, err := pgxpool.NewWithConfig(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				paths, lists := sessionpath.Store{Pool: pool, Schema: schema}, sessionlist.Store{Pool: pool, Schema: schema}
				sides = append(sides, &side{name: "path and list of a sign-in, " + setting.name, run: func(session string) error {
					if _, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: session}); err != nil {
						return err
					}
					_, _, err := lists.Hold(ctx, session, list, time.Hour)
					return err
				}})
			}
			one, err := pgxpool.ParseConfig(url)
			if err != nil {
				t.Fatal(err)
			}
			one.MaxConns = 1
			for _, read := range []struct{ name, sql string }{{"token", tokenRead}, {"held", heldRead}} {
				together, err := pgxpool.NewWithConfig(ctx, one.Copy())
				if err != nil {
					t.Fatal(err)
				}
				defer together.Close()
				sides = append(sides, &side{name: read.name + ", with the setting in one batch", run: func(session string) error {
					var both pgx.Batch
					both.Queue(`select set_config('enable_seqscan', 'off', true)`)
					both.Queue(read.sql, session)
					return together.SendBatch(ctx, &both).Close()
				}})
				for _, unnamed := range []bool{false, true} {
					pool, err := pgxpool.NewWithConfig(ctx, one.Copy())
					if err != nil {
						t.Fatal(err)
					}
					defer pool.Close()
					name, args := read.name+", named", []any{}
					if unnamed {
						name, args = read.name+", unnamed", []any{pgx.QueryExecModeExec}
					}
					sides = append(sides, &side{name: name, run: func(session string) error {
						_, err := pool.Exec(ctx, read.sql, append(slices.Clone(args), session)...)
						return err
					}})
				}
			}
			const rounds, each = 40, 100
			for round := range rounds + 1 {
				for _, s := range sides {
					began := time.Now()
					for i := range each {
						if err := s.run(fmt.Sprintf("many%d", (round*each+i)%rows+1)); err != nil {
							t.Fatal(err)
						}
					}
					if round > 0 {
						s.took += time.Since(began)
					}
				}
			}
			for _, s := range sides {
				fmt.Printf("S|%d rows, counted|%s|%.3f ms each\n", rows, s.name, float64((s.took/(rounds*each)).Microseconds())/1000)
			}
		})
	}
}

func TestMeasureASignIn(t *testing.T) {
	settings := []struct {
		name string
		set  map[string]string
	}{
		{"today", nil},
		{"no seqscan", map[string]string{"enable_seqscan": "off"}},
		{"custom plans", map[string]string{"plan_cache_mode": "force_custom_plan"}},
	}
	for _, setting := range settings {
		for _, few := range []int{0, 1, 3, 20, 300} {
			t.Run(fmt.Sprintf("%s/%d", setting.name, few), func(t *testing.T) {
				ctx := t.Context()
				url := storetest.URL(t)
				admin, err := pgx.Connect(ctx, url)
				if err != nil {
					t.Fatal(err)
				}
				defer admin.Close(context.Background())
				do := func(sql string, args ...any) {
					t.Helper()
					if _, err := admin.Exec(ctx, sql, args...); err != nil {
						t.Fatalf("%s: %v", sql, err)
					}
				}
				config, err := pgxpool.ParseConfig(url)
				if err != nil {
					t.Fatal(err)
				}
				config.MaxConns, config.MinConns = 1, 1
				for k, v := range setting.set {
					config.ConnConfig.RuntimeParams[k] = v
				}
				var notices []string
				config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) { notices = append(notices, n.Message) }
				var schema string
				if err := admin.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
					t.Fatal(err)
				}
				pool, err := pgxpool.NewWithConfig(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				paths, lists := sessionpath.Store{Pool: pool, Schema: schema}, sessionlist.Store{Pool: pool, Schema: schema}
				tokens, st := oauthstore.New(pool), &store.Store{Pool: pool}
				list := sessionlist.List{Access: "all", Projects: []string{"a"}, Identity: "person:a"}
				half := `with p as (select p.* from session_paths p where p.session = $1 and (p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '33 days')
					and set_config('synchronous_commit', 'off', true) is not null for share)
					select p.session is not null from (values (true)) asked left join p on true`
				ops := []struct {
					name string
					run  func(known, fresh string) error
				}{
					{"path: read of a sign-in (Admit)", func(known, _ string) error {
						_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: known})
						return err
					}},
					{"path: first sign-in (Admit, write)", func(_, fresh string) error {
						_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: fresh})
						return err
					}},
					{"path: note (Admit after 2 days)", func(known, _ string) error {
						if _, err := admin.Exec(ctx, `update session_paths set used_at = now() - interval '2 days' where session = $1`, known); err != nil {
							return err
						}
						_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: known})
						return err
					}},
					{"path: read of an introspection (Stored)", func(known, _ string) error {
						_, err := paths.Stored(ctx, sessionpath.Rules{}, sessionpath.Login{Session: known})
						return err
					}},
					{"path: token of a new session that replaces 3 (Tell)", func(known, fresh string) error {
						_, err := paths.Tell(ctx, sessionpath.Rules{}, sessionpath.TokenRequest{Session: "t" + fresh, Holder: "person:a", Programs: []sessionpath.Path{"legacy"}, Replaces: []string{known, "x", "y"}})
						return err
					}},
					{"path: the half of #16813's read", func(known, _ string) error {
						var found bool
						return pool.QueryRow(ctx, half, known).Scan(&found)
					}},
					{"list: write of a sign-in, same list (Hold)", func(known, _ string) error {
						_, _, err := lists.Hold(ctx, known, list, time.Hour)
						return err
					}},
					{"list: first write (Hold)", func(_, fresh string) error {
						_, _, err := lists.Hold(ctx, fresh, list, time.Hour)
						return err
					}},
					{"list: read (Differs)", func(known, _ string) error { _, err := lists.Differs(ctx, known, list); return err }},
					{"hold: read of the hub's hold (natshold.Read)", func(_, _ string) error { _, _, err := natshold.Read(ctx, pool, schema); return err }},
					{"token: read (main pool)", func(known, _ string) error {
						_, _ = tokens.GetAccessTokenSession(ctx, known, oauthstore.NewExchangeSession())
						return nil
					}},
					{"person: held (main pool)", func(known, _ string) error { _, _, err := st.PersonStanding(ctx, known); return err }},
					{"person: kind (main pool)", func(known, _ string) error { _, _, err := st.KeptMemberKind(ctx, known); return err }},
					{"person: write of an answer (main pool)", func(known, _ string) error {
						held := false
						return st.KeepPersonAnswer(ctx, known, "full", &held, time.Now(), nil)
					}},
					{"operator: a page of 100 changed sessions", func(_, _ string) error {
						_, _, err := paths.ChangedSince(ctx, time.Now().Add(-time.Hour), "", 100)
						return err
					}},
					{"operator: a session's state (Read)", func(known, _ string) error { _, err := paths.Read(ctx, known); return err }},
				}
				sweeps := []struct {
					name, table, column, before string
					run                         func() error
				}{
					{"sweep: paths", "session_paths", "used_at", "40 days", func() error { return paths.Sweep(ctx) }},
					{"sweep: lists", "session_lists", "ends_at", "1 minute", func() error { return lists.Sweep(ctx) }},
				}
				for _, table := range tables {
					do(`alter table ` + table + ` set (autovacuum_enabled = false)`)
				}
				for _, fill := range fills {
					do(fmt.Sprintf(fill, "few", few))
				}
				do(`analyze`)
				for i := range 8 {
					for _, o := range ops {
						if err := o.run("few1", fmt.Sprintf("early%d", i)); err != nil {
							t.Fatalf("%s: %v", o.name, err)
						}
					}
					for _, s := range sweeps {
						if err := s.run(); err != nil {
							t.Fatal(err)
						}
					}
				}
				for _, fill := range fills {
					do(fmt.Sprintf(fill, "many", many))
				}
				reads := func() (seq, idx int) {
					t.Helper()
					if _, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`, pgx.QueryExecModeSimpleProtocol); err != nil {
						t.Fatal(err)
					}
					if err := admin.QueryRow(ctx, `select sum(seq_tup_read)::int, sum(coalesce(idx_tup_fetch, 0))::int from pg_stat_user_tables where relname = any($1)`, tables).Scan(&seq, &idx); err != nil {
						t.Fatal(err)
					}
					return seq, idx
				}
				planOf := func(run func() error) string {
					notices = nil
					for _, q := range []string{`load 'auto_explain'`, `set auto_explain.log_min_duration = 0`, `set client_min_messages = log`} {
						if _, err := pool.Exec(ctx, q, pgx.QueryExecModeSimpleProtocol); err != nil {
							return "no auto_explain: " + err.Error()
						}
					}
					notices = nil
					_ = run()
					var plans []string
					for _, n := range notices {
						if strings.Contains(n, "plan:") {
							plans = append(plans, shape(n))
						}
					}
					_, _ = pool.Exec(ctx, `set auto_explain.log_min_duration = -1`, pgx.QueryExecModeSimpleProtocol)
					return strings.Join(plans, " || ")
				}
				for i, o := range ops {
					const times = 20
					known, fresh := fmt.Sprintf("many%d", many/2+i), fmt.Sprintf("late%d-", i)
					if strings.Contains(o.name, "note") {
						do(`update session_paths set used_at = now() - interval '2 days' where session = $1`, known)
					}
					seq, idx := reads()
					if err := o.run(known, fresh+"first"); err != nil {
						t.Fatal(err)
					}
					seqAfter, idxAfter := reads()
					began := time.Now()
					for n := range times {
						if err := o.run(known, fmt.Sprintf("%s%d", fresh, n)); err != nil {
							t.Fatal(err)
						}
					}
					took := time.Since(began) / times
					fmt.Printf("M|%s|from %d rows|%s|%.3f ms|seq %d|idx %d|%s\n", setting.name, few, o.name, float64(took.Microseconds())/1000, seqAfter-seq, idxAfter-idx,
						planOf(func() error { return o.run(known, fresh+"plan") }))
				}
				for _, s := range sweeps {
					do(`update ` + s.table + ` set ` + s.column + ` = now() - interval '` + s.before + `' where session like 'many1%'`)
					var spent int
					if err := admin.QueryRow(ctx, `select count(*) from `+s.table+` where session like 'many1%'`).Scan(&spent); err != nil {
						t.Fatal(err)
					}
					seq, idx := reads()
					began := time.Now()
					if err := s.run(); err != nil {
						t.Fatal(err)
					}
					took := time.Since(began)
					seqAfter, idxAfter := reads()
					var left int
					if err := admin.QueryRow(ctx, `select count(*) from `+s.table+` where session like 'many1%'`).Scan(&left); err != nil {
						t.Fatal(err)
					}
					fmt.Printf("M|%s|from %d rows|%s|%.3f s|seq %d|idx %d|%d of %d deleted|%s\n", setting.name, few, s.name, took.Seconds(), seqAfter-seq, idxAfter-idx, spent-left, spent, planOf(s.run))
				}
				if few == 20 {
					do(`analyze`)
					const signIns = 3000
					began := time.Now()
					for i := range signIns {
						known := fmt.Sprintf("many%d", 2000+i)
						if _, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: known}); err != nil {
							t.Fatal(err)
						}
						if _, _, err := lists.Hold(ctx, known, list, time.Hour); err != nil {
							t.Fatal(err)
						}
					}
					fmt.Printf("M|%s|%d sign-ins on counted tables|path and list|%.3f ms each\n", setting.name, signIns, float64((time.Since(began)/signIns).Microseconds())/1000)
				}
			})
		}
	}
}
EOF
go vet -tags testhooks ./internal/cipher/logindb/ && go test -tags testhooks -count=1 -timeout 30m -run "${1:-TestMeasure}" ./internal/cipher/logindb/ -v 2>&1 | grep -E "^[MCRS]\||^ *--- |FAIL|panic|^ok|_test.go:[0-9]+:|cannot|undefined"
rc=${PIPESTATUS[0]}; echo "POOL_MEASURE_EXIT $rc"
