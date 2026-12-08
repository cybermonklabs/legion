package pgdsn

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

func TestLoopbackConfigChecksEveryNativeHostWithoutPrintingCredentials(t *testing.T) {
	// Not parallel: pgx reads PGHOST and service settings from the process environment.
	var inherited []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PG") {
			inherited = append(inherited, name)
		}
	}
	fixtureenv.Unset(t, inherited...)
	for _, dsn := range []string{
		"postgres://u@127.0.0.1/d",
		"postgres://u@[::1]/d",
		"postgres://u@LOCALHOST/d",
		"host=127.0.0.2,::1 dbname=d sslmode=disable",
		"postgres:///d?host=/var/run/postgresql",
	} {
		if config, err := LoopbackConfig("DATABASE_URL", dsn); err != nil || config == nil {
			t.Errorf("local configuration: %v", err)
		}
	}
	const secret = "never-print-this-password"
	for _, row := range []struct{ dsn, host string }{
		{"postgres://u:" + secret + "@db.example.com/d", "db.example.com"},
		{"host=127.0.0.1,db.example.com dbname=d password=" + secret, "db.example.com"},
		{"postgres://u:" + secret + "@127.0.0.1/d?host=db.example.com", "db.example.com"},
		{"host=::ffff:127.0.0.1 dbname=d", "::ffff:127.0.0.1"},
		{"host=::1%lo dbname=d", "::1%lo"},
		{"host=app:" + secret + " dbname=d", ""},
		{"postgres://u:" + secret + "@[broken/d", ""},
	} {
		config, err := LoopbackConfig("DATABASE_URL", row.dsn)
		if config != nil || err == nil {
			t.Fatal("unsafe configuration was accepted")
		}
		if text := err.Error(); strings.Contains(text, secret) || !strings.Contains(text, "DATABASE_URL") || !strings.Contains(text, row.host) {
			t.Errorf("unsafe or incomplete diagnostic: %s", text)
		}
	}
	t.Setenv("PGHOST", "db.example.com")
	if _, err := LoopbackConfig("DATABASE_URL", "postgres:///d"); err == nil || !strings.Contains(err.Error(), "db.example.com") {
		t.Errorf("inherited remote PGHOST: %v", err)
	}
	t.Setenv("PGHOST", "app:"+secret)
	if _, err := LoopbackConfig("DATABASE_URL", "postgres:///d"); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("inherited credential-shaped PGHOST was not refused safely: %v", err)
	}
}
