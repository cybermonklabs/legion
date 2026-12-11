package dashboard

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAPublishAtOwnerLockProtocolZeroIsRefused(t *testing.T) {
	pool := storetest.Open(t).Pool
	const entry = "/assets/index-a1.js"
	dist := writeDist(t, map[string][]byte{
		"index.html":         page(entry, "current"),
		"assets/index-a1.js": []byte("export const dashboard = true"),
	})
	current, err := Publish(t.Context(), pool, dist, "current")
	if err != nil {
		t.Fatalf("publish with this build's owner-lock protocol: %v", err)
	}

	const refusal = "dashboard_builds refuses owner-lock protocol 0; use a build that carries 91be99d7ce57 or later (the rollback floor in packages/envoy/cmd/dispatch/README.md)"
	const insert = `insert into dashboard_builds (build, entry, commit) values ($1, $2, $3)`
	for _, row := range []struct {
		name, build, sql string
	}{
		{"new row", "earlier", insert},
		{"existing row", current.Build, insert + ` on conflict (build) do update set last_started_at = now()`},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := pool.Exec(t.Context(), row.sql, row.build, entry, "earlier")
			if err == nil {
				t.Fatalf("publish without owner_lock_protocol succeeded; want SQLSTATE 23514 and %q", refusal)
			}
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" ||
				!strings.Contains(pgErr.Message, "dashboard_builds") ||
				!strings.Contains(pgErr.Message, "owner-lock protocol 0") ||
				!strings.Contains(pgErr.Message, "use a build that carries 91be99d7ce57 or later") {
				t.Fatalf("publish without owner_lock_protocol: %v; want SQLSTATE 23514 and a message like %q", err, refusal)
			}
		})
	}
}
