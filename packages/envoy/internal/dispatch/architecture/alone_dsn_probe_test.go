package architecture

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAloneServerDSNProbe(t *testing.T) {
	t.Logf("alone-dsn-probe: RT_PASS=%q DISPATCH_TEST_DATABASE_URL_FROM=%q DISPATCH_TEST_BAZEL_TEMPLATE=%q",
		os.Getenv("RT_PASS"), os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM"), os.Getenv("DISPATCH_TEST_BAZEL_TEMPLATE"))
	for _, name := range []string{"LEGION_TEST_PG_DSN", "BROKER_TEST_DATABASE_URL", "DISPATCH_TEST_DATABASE_URL"} {
		raw := os.Getenv(name)
		parsed, err := url.Parse(raw)
		if raw == "" || err != nil {
			t.Errorf("alone-dsn-probe: %s is unset or does not parse: %v", name, err)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		served := "no answer"
		conn, err := pgx.Connect(ctx, raw)
		if err == nil {
			err = conn.QueryRow(ctx, "select current_setting('port') || ' ' || current_setting('data_directory')").Scan(&served)
			_ = conn.Close(ctx)
		}
		cancel()
		t.Logf("alone-dsn-probe: %s names host %s; the server it reaches answers port and data directory %q (error %v)", name, parsed.Host, served, err)
		if parsed.Port() != "5434" || err != nil || !strings.HasPrefix(served, "5434 ") {
			t.Errorf("alone-dsn-probe: %s is not on the alone server, port 5434: host %s, server %q, error %v", name, parsed.Host, served, err)
		}
	}
}
