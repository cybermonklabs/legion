package testdb

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// brokerDatabaseURLEnv names the server the target's postgres service starts
// (bazel/go/services.bzl).
const brokerDatabaseURLEnv = "BROKER_TEST_DATABASE_URL"

// A scratch database CreateScratch makes from template0 runs with JIT off, a setting of its own
// (pg_db_role_setting, where WithoutJIT writes it), which a server whose own jit is off cannot
// stand in for, and holds no extension but plpgsql, as template0 does: a copy of template1, which
// on a pod's server holds more, would hold those too. Neither %v nor %#v of it prints its URL,
// which carries the server's password, and both print its name. Drop removes it from the server.
// ServerOf refuses a URL of another scheme without quoting its password.
func TestAScratchDatabaseIsMadeAndDropped(t *testing.T) {
	t.Parallel()
	server := os.Getenv(brokerDatabaseURLEnv)
	if server == "" {
		SkipOutsideCI(t, "set %s to the server to make the scratch database on, as the target's postgres service does", brokerDatabaseURLEnv)
	}
	ctx := testwait.Context(t)
	scratch, err := CreateScratch(ctx, server, "template0", "testdb_scratch")
	if err != nil {
		t.Fatal(err)
	}
	dropped := false
	t.Cleanup(func() {
		if !dropped {
			if err := scratch.Drop(context.Background(), server); err != nil {
				t.Error(err)
			}
		}
	})
	if !strings.HasPrefix(scratch.Name, "testdb_scratch_") {
		t.Errorf("the scratch database is named %q; want testdb_scratch_ and random hex", scratch.Name)
	}

	conn, err := Connect(ctx, "the scratch database's URL", scratch.URL())
	if err != nil {
		t.Fatal(err)
	}
	var jit string
	var own bool
	var extensions []string
	err = conn.QueryRow(ctx, `select current_setting('jit'), coalesce((
			select bool_or(c = 'jit=off')
			from pg_database d
			join pg_db_role_setting r on r.setdatabase = d.oid and r.setrole = 0, unnest(r.setconfig) c
			where d.datname = current_database()), false),
		array(select extname::text from pg_extension order by 1)`).Scan(&jit, &own, &extensions)
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if jit != "off" || !own || strings.Join(extensions, ",") != "plpgsql" {
		t.Errorf("the scratch database runs with jit %s, holds jit = off of its own: %t, and holds the extensions %q; want jit off, set on the database, and plpgsql alone, as template0 holds",
			jit, own, extensions)
	}

	printed := fmt.Sprintf("%v %#v", scratch, scratch)
	parsed, err := url.Parse(server)
	if err != nil {
		t.Fatal("the server's URL does not parse") // url.Parse's error quotes the URL
	}
	password, _ := parsed.User.Password()
	if !strings.Contains(printed, scratch.Name) || strings.Contains(printed, "://") || (password != "" && strings.Contains(printed, password)) {
		t.Errorf("%%v and %%#v of the scratch database print %q; want its name, and neither its URL nor the server's password", printed)
	}

	if err := scratch.Drop(ctx, server); err != nil {
		t.Fatal(err)
	}
	dropped = true
	admin, err := Connect(ctx, "the server's URL", server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	var left int
	if err := admin.QueryRow(ctx, `select count(*) from pg_database where datname = $1`, scratch.Name).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("the server still holds the database %s after its Drop", scratch.Name)
	}

	if _, err := ServerOf("--database-url", "mysql://u:secret@h/d"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("ServerOf of a mysql:// URL = %v; want a refusal that does not quote its password", err)
	}
}
