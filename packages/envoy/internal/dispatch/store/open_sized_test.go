package store

import (
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestOpenSizedUsesTheSelectedPoolBoundsAndRefusesADSNPoolSize(t *testing.T) {
	t.Parallel()
	admin := adminDatabaseURL(t)
	raw := testdb.DatabaseOn(t, admin.String(), "", "dispatch_sized_test")
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	query := server.Query()
	query.Set("pool_min_conns", "4")
	query.Set("pool_min_idle_conns", "4")
	server.RawQuery = query.Encode()
	database, err := OpenSized(t.Context(), server.String(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	config := database.Pool.Config()
	if config.MaxConns != 2 || config.MinConns != 2 || config.MinIdleConns != 2 {
		t.Fatalf("pool limits max=%d min=%d idle=%d, want 2 each", config.MaxConns, config.MinConns, config.MinIdleConns)
	}
	query.Set(poolSizeParam, "4")
	server.RawQuery = query.Encode()
	if opened, err := OpenSized(t.Context(), server.String(), 2); err == nil {
		opened.Pool.Close()
		t.Fatal("the sized store ignored a DSN pool size")
	} else if !strings.Contains(err.Error(), poolSizeParam) || !strings.Contains(err.Error(), "fixed at 2") || strings.Contains(err.Error(), "--template-on") {
		t.Fatalf("pool-size refusal = %v; want the selected size and no template flag", err)
	}
}
