#!/usr/bin/env bash
# people-restore-measure.sh LOGINS: what the end of a restored database costs with that many logins and their tokens; the test file exists on the runner alone
set -uo pipefail
cat > packages/envoy/internal/cipher/enroll/restored_measure_test.go <<'EOF'
package enroll

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

type spent struct {
	n          int
	total, max time.Duration
}
type tracer struct{ by map[string]*spent }
type startKey struct{}
type started struct {
	sql string
	at  time.Time
}

func (r *tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, startKey{}, started{d.SQL, time.Now()})
}
func (r *tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	s, ok := ctx.Value(startKey{}).(started)
	if !ok {
		return
	}
	e := r.by[s.sql]
	if e == nil {
		e = &spent{}
		r.by[s.sql] = e
	}
	d := time.Since(s.at)
	e.n++
	e.total += d
	e.max = max(e.max, d)
}
func (r *tracer) print(t *testing.T, title string) {
	keys := make([]string, 0, len(r.by))
	for k := range r.by {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return int(r.by[b].total - r.by[a].total) })
	for i, k := range keys {
		if i == 14 {
			break
		}
		s := r.by[k]
		fmt.Printf("MEASURE %s n=%d total=%s max=%s %.90s\n", title, s.n, s.total.Round(time.Millisecond), s.max.Round(time.Microsecond), strings.Join(strings.Fields(k), " "))
	}
}

func TestMeasureRestored(t *testing.T) {
	logins, err := strconv.Atoi(os.Getenv("MEASURE_LOGINS"))
	require.NoError(t, err)
	r := newEndRig(t)
	ctx := context.Background()
	pool := r.svc.Store.Pool
	cred := mintCredential(t, r.svc, str("ada@example.com"), nil, "box")
	enrolled := r.session(t, cred, "box")
	insertLiveGrant(t, r.svc, enrolled.ID)
	insertSignIn(t, r.svc, cred, "ada@example.com")
	id := cred.ID.String()
	own := oauthstore.Origin{Own: oauthstore.OwnLogin}
	r.storeToken(t, "access", own, id)
	require.NoError(t, r.tokens.CreateRefreshTokenSession(r.pinned(t, ctx), "refresh", "access", r.tokenRequest(t, "refresh", own, id)))
	fill := func(sql string) {
		began := time.Now()
		tag, err := pool.Exec(ctx, sql, )
		require.NoError(t, err, sql)
		fmt.Printf("MEASURE fill %d rows in %s: %.60s\n", tag.RowsAffected(), time.Since(began).Round(time.Millisecond), strings.Join(strings.Fields(sql), " "))
	}
	fill(fmt.Sprintf(`create table m as select n, gen_random_uuid() id, gen_random_uuid() eid, gen_random_uuid() rid, gen_random_uuid() gid,
		translate(rtrim(encode(sha256(n::text::bytea), 'base64'), '='), '+/', '-_') tp from generate_series(1, %d) n`, logins))
	fill(`insert into launcher_credentials select (jsonb_populate_record(c, jsonb_build_object('id', m.id, 'key_thumbprint', m.tp))).* from launcher_credentials c, m`)
	fill(`insert into enrollments select (jsonb_populate_record(e, jsonb_build_object('id', m.eid, 'launcher_credential_id', m.id, 'runtime_id', 'box-'||m.n, 'thumbprint', m.tp))).* from enrollments e, m`)
	fill(`insert into requests select (jsonb_populate_record(q, jsonb_build_object('id', m.rid, 'enrollment_id', m.eid))).* from requests q, m`)
	fill(`insert into grants select (jsonb_populate_record(g, jsonb_build_object('id', m.gid, 'enrollment_id', m.eid, 'request_id', m.rid))).* from grants g, m`)
	fill(`insert into person_signins select (jsonb_populate_record(p, jsonb_build_object('id', gen_random_uuid(), 'thumbprint', m.tp))).* from person_signins p, m`)
	const token = `(jsonb_populate_record(a, jsonb_build_object('signature', m.n||'-'||k, 'request_id', m.n||'-'||k, 'credential_id', m.id,
		'active', k <= %d, 'request', jsonb_set(jsonb_set(a.request, '{session,jwk_thumbprint}', to_jsonb(m.tp)), '{session,extra,person}', '"ada@example.com"')))).*`
	fill(`insert into oauth_access_tokens select ` + fmt.Sprintf(token, 3) + ` from oauth_access_tokens a, m, generate_series(1, 6) k`)
	fill(`insert into oauth_refresh_tokens select ` + fmt.Sprintf(token, 1) + ` from oauth_refresh_tokens a, m, generate_series(1, 2) k`)
	if os.Getenv("MEASURE_ANALYZE") != "" {
		fill(`vacuum analyze`)
	}
	var sizes string
	require.NoError(t, pool.QueryRow(ctx, `select string_agg(relname||'='||pg_size_pretty(pg_total_relation_size(oid)), ' ') from pg_class where relkind='r' and relname in ('launcher_credentials','enrollments','grants','requests','person_signins','oauth_access_tokens','oauth_refresh_tokens')`).Scan(&sizes))
	fmt.Println("MEASURE sizes", sizes)

	config := pool.Config()
	trace := &tracer{by: map[string]*spent{}}
	config.ConnConfig.Tracer = trace
	traced, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer traced.Close()
	on := r.on(t, traced)

	const each = 200
	tx, err := traced.Begin(ctx)
	require.NoError(t, err)
	rows, err := tx.Query(ctx, `select id::text from launcher_credentials where revoked_at is null order by id limit $1`, each)
	require.NoError(t, err)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	began := time.Now()
	for _, id := range ids {
		_, err := on.svc.endLiveCredential(ctx, tx, id, "measure", "measure")
		require.NoError(t, err)
	}
	took := time.Since(began)
	fmt.Printf("MEASURE by the service's own end of a login: %d logins in %s, so %d logins in about %s\n", each, took.Round(time.Millisecond), logins, (took * time.Duration(logins) / each).Round(time.Second))
	require.NoError(t, tx.Rollback(ctx))
	trace.print(t, "own-end")
	clear(trace.by)

	var from, to string
	require.NoError(t, pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&from))
	for run := range 2 {
		began = time.Now()
		ended, err := on.endRestored(ctx)
		require.NoError(t, err)
		fmt.Printf("MEASURE run %d: %+v in %s\n", run+1, ended, time.Since(began).Round(time.Millisecond))
		trace.print(t, fmt.Sprintf("run-%d", run+1))
		clear(trace.by)
	}
	require.NoError(t, pool.QueryRow(ctx, `select pg_size_pretty(pg_current_wal_insert_lsn() - $1::pg_lsn)`, from).Scan(&to))
	fmt.Println("MEASURE wal", to)
	_ = store.Store{}
}
EOF
for analyze in '' 1; do
  printf 'MEASURE_ROUND analyzed=%s\n' "${analyze:-no}"
  MEASURE_LOGINS=$1 MEASURE_ANALYZE=$analyze go -C packages/envoy test -v -tags testhooks -count=1 -timeout 25m -run 'TestMeasureRestored' ./internal/cipher/enroll/ 2>&1 | grep -E '^MEASURE|^ok|^FAIL|^---|_test.go:'
  printf 'MEASURE_EXIT %d\n' "${PIPESTATUS[0]}"
done
